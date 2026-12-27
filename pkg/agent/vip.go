package agent

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/vip"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// superviseVIP takes part in the VIP election until ctx ends. A stopped election starts again with
// the control plane's backoff. A failure is logged only when it differs from the previous one, so
// an etcd outage does not fill the log.
func (k *side) superviseVIP(ctx context.Context) {
	backoff, last := restartBackoff, ""
	for {
		started := time.Now()
		err := k.runVIP(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errEtcdTrustChanged) {
			log.Print("kubernetes: the node's materials changed the etcd CAs; starting the VIP election again")
			continue
		}
		// After a long run this is a new failure, so the backoff starts over.
		if time.Since(started) > maxRestartBackoff {
			backoff, last = restartBackoff, ""
		}
		if msg := err.Error(); msg != last {
			log.Printf("kubernetes: the VIP election stopped: %v; starting it again", err)
			last = msg
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxRestartBackoff)
	}
}

func (k *side) runVIP(ctx context.Context) error {
	if err := k.state.CheckPrepared(); err != nil {
		return err
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return err
	}
	c, err := k.cluster()
	if err != nil {
		return err
	}
	n, err := k8s.ReadNode(k.state.NodeFile)
	if err != nil {
		return err
	}
	addrs, err := k.hooks.VIPAddresses(c, k.state)
	if err != nil {
		return err
	}
	cli, err := k.dialEtcd(c, share)
	if err != nil {
		return err
	}
	// Read the materials for each check. While the Kubernetes CAs rotate, the API server's
	// certificate may come from a CA that was not in the materials when this election started.
	healthy := func(ctx context.Context) bool {
		current, err := k.state.ReadSecrets()
		if err != nil {
			current = share
		}
		return k.hooks.APIServerReady(ctx, c, current)
	}
	election := &vip.Election{
		Client:    cli.Client,
		Name:      n.Name,
		Healthy:   healthy,
		Addresses: addrs,
		TTL:       k.timing.VIPTTL,
		Interval:  k.timing.VIPInterval,
		Holding:   &k.vipHolder,
		StandDown: &k.vipStandDown,
	}
	defer election.Close()
	// The client keeps the CAs it was dialled with, both to verify etcd and to renew its
	// credential. A rotation of the etcd CA replaces them. The election then ends as it does when
	// chalkd stops, releasing the VIPs and resigning, and starts again with the new materials.
	var wg sync.WaitGroup
	defer wg.Wait()
	ectx, restart := context.WithCancelCause(ctx)
	defer restart(nil)
	wg.Go(func() { watchEtcdTrust(ectx, k.state, share, k.timing.VIPInterval, restart) })
	err = election.Run(ectx)
	if ctx.Err() == nil && errors.Is(context.Cause(ectx), errEtcdTrustChanged) {
		return errEtcdTrustChanged
	}
	return err
}

// errEtcdTrustChanged means that the node's materials have different trusted etcd CAs or a
// different issuing one.
var errEtcdTrustChanged = errors.New("the node's materials changed the etcd CAs")

// watchEtcdTrust calls restart with errEtcdTrustChanged once the unit's credentials have other etcd
// CAs than started, whether trusted or issuing. It checks every interval until ctx ends. Unreadable
// materials are ignored, and the election goes on.
func watchEtcdTrust(ctx context.Context, s knode.State, started kpki.Secrets, interval time.Duration, restart context.CancelCauseFunc) {
	want := etcdTrust(started)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		if current, err := s.ReadSecrets(); err == nil && etcdTrust(current) != want {
			restart(errEtcdTrustChanged)
			return
		}
	}
}

// etcdTrust returns what chalkd's etcd client uses of the materials: the issuing etcd CA and the
// bundle it verifies etcd with.
func etcdTrust(s kpki.Secrets) string {
	if s.EtcdCA == nil {
		return ""
	}
	return s.EtcdCA.Certificate + "\n" + s.EtcdCABundle()
}

// apiServerReady reports whether the node's API server is ready.
func apiServerReady(ctx context.Context, c k8s.Cluster, share kpki.Secrets) bool {
	return readyz(ctx, c.LocalAPIServer(), "", share)
}

// endpointReady reports whether an API server is ready at the cluster's endpoint. It asks at each
// of the endpoint's addresses, so it needs no DNS.
func endpointReady(ctx context.Context, c k8s.Cluster, share kpki.Secrets) bool {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		log.Printf("the cluster endpoint: %v", err)
		return false
	}
	if len(c.EndpointAddresses) == 0 {
		return readyz(ctx, c.Endpoint, "", share)
	}
	return slices.ContainsFunc(c.EndpointAddresses, func(ip netip.Addr) bool {
		return readyz(ctx, c.Endpoint, net.JoinHostPort(ip.Unmap().String(), cmp.Or(u.Port(), "443")), share)
	})
}

// readyz reports whether the API server at the URL is ready. It connects to addr, or to the URL's
// host if addr is empty.
func readyz(ctx context.Context, apiServer, addr string, share kpki.Secrets) bool {
	roots, err := pki.BundlePool(share.CABundle())
	if err != nil {
		log.Printf("the API server's readiness is unknown: the share's CA: %v", err)
		return false
	}
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, host string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, cmp.Or(addr, host))
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(apiServer, "/")+"/readyz", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// vipState returns "holder" or "standby", depending on whether the node holds the cluster's VIPs.
// It asks the election this process runs. With NoVIP it looks for the addresses that chalkos-k8s
// vip adds to the node's interfaces. If it cannot tell, it returns "unknown: " and the reason; the
// node may then hold the VIPs.
func (k *side) vipState(c k8s.Cluster) string {
	held := k.vipHolder.Holds()
	if k.o.NoVIP {
		var err error
		if held, err = k.hooks.HoldsVIP(c); err != nil {
			return "unknown: " + err.Error()
		}
	}
	if held {
		return "holder"
	}
	return "standby"
}

// VIPStandDown is how long a node stays out of the VIP election after vip-release. It is longer
// than a reboot, after which chalkos-k8s vip starts anew. ResumeVIP ends it when the reboot is
// called off. If nothing calls ResumeVIP, for example because the run was killed, the node still
// takes part again soon.
const VIPStandDown = 10 * time.Minute

// VIPReleaseTimeout bounds ReleaseVIP. A holder hands the VIPs off within the lifetime of its
// lease. If removing them keeps failing, ReleaseVIP can report the reason before the hook stops
// waiting.
const VIPReleaseTimeout = 45 * time.Second

// ReleaseVIP makes the node stand down from the VIP election for VIPStandDown, as before a reboot.
// This includes a node that does not hold the VIPs, because it may be winning the election just
// now. A holder releases the VIPs and resigns, so another control plane takes them over while this
// node's API server still answers. It returns once the node no longer holds the VIPs, or with an
// error when ctx ends or VIPReleaseTimeout passes. If removing the VIPs fails, the node may still
// hold them.
func (a *Agent) ReleaseVIP(ctx context.Context) (rollout.VIPReleased, error) {
	k := a.k
	ctx, cancel := context.WithTimeout(ctx, VIPReleaseTimeout)
	defer cancel()
	held := k.vipHolder.Holds()
	k.vipStandDown.For(VIPStandDown)
	for k.vipHolder.Holds() {
		select {
		case <-ctx.Done():
			if err := k.vipHolder.RemovalFailed(); err != nil {
				return rollout.VIPReleased{}, fmt.Errorf("the node may still hold the VIPs: %w", err)
			}
			return rollout.VIPReleased{}, fmt.Errorf("the node still holds the VIPs: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	return rollout.VIPReleased{Released: held}, nil
}

// ResumeVIP ends the stand-down of ReleaseVIP, so that the node takes part in the VIP election
// again. The run calls it through vip-resume after a reboot that was called off.
func (a *Agent) ResumeVIP() rollout.VIPResumed {
	return rollout.VIPResumed{Resumed: a.k.vipStandDown.End()}
}

// releaseVIP asks chalkos-k8s vip to hand off the VIPs of the cluster c, before the node leaves
// etcd. An election that the agent runs itself has done that once stopLoops returned. If the
// process does not hand them off, the node leaves all the same, and the VIPs move once their lease
// expires.
func (k *side) releaseVIP(ctx context.Context, c k8s.Cluster) {
	if err := k.askVIP(ctx, c, "/vip/release", &rollout.VIPReleased{}); err != nil {
		log.Printf("kubernetes: chalkos-k8s vip did not release the VIPs before the node leaves etcd: %v", err)
	}
}

// resumeVIP undoes releaseVIP after a leave that failed.
func (k *side) resumeVIP(ctx context.Context, c k8s.Cluster) {
	if err := k.askVIP(ctx, c, "/vip/resume", &rollout.VIPResumed{}); err != nil {
		log.Printf("kubernetes: chalkos-k8s vip may stay out of the VIP election for %v: %v", VIPStandDown, err)
	}
}

// askVIP sends a POST request to chalkos-k8s vip, waits up to stopTimeout for the answer and
// decodes it into out. It does nothing if the agent runs the VIP election itself or the cluster c
// has no VIPs.
func (k *side) askVIP(ctx context.Context, c k8s.Cluster, endpoint string, out any) error {
	if !k.o.NoVIP || len(c.VIP.Addresses) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	return Ask(ctx, k.o.VIPSocket, http.MethodPost, endpoint, nil, out)
}
