package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/vip"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// superviseVIP takes part in the VIP election until ctx ends. An election that stops starts again
// with the control plane's backoff, and a failure is logged when it differs from the one before,
// so an etcd outage does not fill the log.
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
		// An election that ran for a while failed afresh rather than again.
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
	// The materials are read for each check: while the Kubernetes CAs rotate, the API server may serve
	// a certificate of a CA the materials this election started with does not hold.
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
	// The client verifies etcd and renews its credential with the CAs of the materials it was dialled
	// with, which a rotation of the etcd CA replaces. On such a change the election ends as when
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

// errEtcdTrustChanged means the node's materials changed the etcd CAs it trusts or the one that
// issues its credential.
var errEtcdTrustChanged = errors.New("the node's materials changed the etcd CAs")

// watchEtcdTrust calls restart with errEtcdTrustChanged once the materials in STATE differ from
// started in its etcd CAs or the issuing one, looking every interval until ctx ends. Materials that
// cannot be read change nothing: the election keeps what it has.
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

// etcdTrust is what chalkd's etcd client takes from the materials: the issuing etcd CA and the
// bundle it verifies etcd with.
func etcdTrust(s kpki.Secrets) string {
	if s.EtcdCA == nil {
		return ""
	}
	return s.EtcdCA.Certificate + "\n" + s.EtcdCABundle()
}

// apiServerReady reports whether the node's API server answers ready.
func apiServerReady(ctx context.Context, c k8s.Cluster, share kpki.Secrets) bool {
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
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.LocalAPIServer()+"/readyz", nil)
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

// vipState is whether the node holds the cluster's VIPs, "holder" or "standby": by the election
// this process runs, or, with NoVIP, by the addresses chalkos-k8s vip adds to the node's
// interfaces. A node that cannot tell is "unknown: " and why, and may hold them.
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

// vipStandDown is how long a node stays out of the VIP election after vip-release: longer than a
// reboot takes, after which chalkos-k8s vip starts afresh, and short enough that a node whose
// reboot was called off campaigns again.
const vipStandDown = 10 * time.Minute

// VIPReleaseTimeout bounds ReleaseVIP: a holder hands the VIPs off within the lifetime of its
// lease, and one whose removal of them keeps failing answers why before the hook stops waiting.
const VIPReleaseTimeout = 45 * time.Second

// ReleaseVIP makes the node stand down from the VIP election for vipStandDown, as before its
// reboot: a holder releases the VIPs and resigns, so another control plane takes them over while
// this node's API server still answers. It returns once the node no longer holds them, or when ctx
// ends or VIPReleaseTimeout passed; a node whose removal of the VIPs fails holds them still.
func (a *Agent) ReleaseVIP(ctx context.Context) (rollout.VIPReleased, error) {
	k := a.k
	ctx, cancel := context.WithTimeout(ctx, VIPReleaseTimeout)
	defer cancel()
	held := k.vipHolder.Holds()
	k.vipStandDown.For(vipStandDown)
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
