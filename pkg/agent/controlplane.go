package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/addons"
	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/translate"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
	"github.com/chalkos-dev/chalkos/pkg/chalkd/renewal"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// controlPlaneRenewal renews the control plane's certificates.
func (k *side) controlPlaneRenewal() *renewal.Renewal {
	return renewal.New("Kubernetes control-plane certificates", k.controlPlaneDue, k.renewControlPlane)
}

// controlPlaneDue reports whether the control plane's certificates are to be renewed or its static
// pods rendered again, and when the first certificate expires.
func (k *side) controlPlaneDue(now time.Time) (bool, time.Time, error) {
	// While a preparation runs, as right after boot, the certificates may not be there yet or may
	// be about to be replaced. If it keeps ones that are due, the next check finds them.
	if prepared, err := k.state.Prepared(); err != nil || !prepared {
		return false, time.Time{}, err
	}
	renewAt, first, err := k.state.ControlPlaneRenewAt()
	if errors.Is(err, fs.ErrNotExist) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, err
	}
	// Static pods that are missing or still use the previous certificates are rendered at once.
	stale, err := k.state.StaticPodsStale()
	if err != nil {
		return false, first.NotAfter, err
	}
	k.mu.Lock()
	recovering := k.recoveryStepLocked() != ""
	k.mu.Unlock()
	if recovering {
		// A recovery of etcd removes the static pods and renders them again itself.
		return false, first.NotAfter, nil
	}
	return stale || !now.Before(renewAt), first.NotAfter, nil
}

// errNotDue ends a renewal that has nothing to do any more.
var errNotDue = errors.New("the control plane's certificates are not due")

// renewControlPlane renews the control plane's certificates. After it replaced the certificates and
// the static pods, it passes its restart reservation to releaseRenewal, with the certificate etcd
// serves once the kubelet has restarted it. The reservation therefore stays while the member still
// runs on the previous certificate. If a renewal fails after it reserved the restart, the
// reservation ends with its lease.
//
// If static pods were missing, the renewal may have waited for what removed them and rendered them
// again, such as a recovery of etcd. Certificates that are not due then stay, because new ones would
// restart etcd once more for no reason.
func (k *side) renewControlPlane(ctx context.Context, now time.Time) error {
	var lease int64
	stale, err := k.state.StaticPodsStale()
	if err != nil {
		log.Printf("kubernetes: look for stale static pods: %v", err)
	}
	err = k.state.RenewControlPlane(ctx, now, func(ctx context.Context) error {
		if stale {
			if due, _, err := k.controlPlaneDue(now); err != nil {
				return err
			} else if !due {
				return errNotDue
			}
		}
		var err error
		lease, err = k.mayRestartEtcd(ctx)
		return err
	})
	if errors.Is(err, errNotDue) {
		return nil
	}
	if err != nil || lease == 0 {
		return err
	}
	cert, err := readCertificate(filepath.Join(k.state.PKI, kpki.FileEtcdServer))
	if err != nil {
		log.Printf("kubernetes: the restart reservation of the renewal stays until its lease ends: etcd's server certificate %v", err)
		return nil
	}
	k.mu.Lock()
	k.renewal = renewalRestart{lease: lease, cert: cert}
	k.mu.Unlock()
	return nil
}

// Renewing a control plane's certificates restarts its etcd member, so the renewal reserves the
// restart in etcd at etcdRestartKey for etcdRestartTTL. Meanwhile the other control planes hold
// back their renewals and reboots, and the rollout's etcd-quorum gate counts the member as
// unhealthy.
//
// The renewal takes the reservation while it holds the lock on the certificates, right before it
// writes them and the static pods. The kubelet then notices the changed manifest within its file
// check (20 seconds by default) and stops etcd within its grace period (30 seconds by default).
// Five minutes leave room for a node that is slow at both, without holding up the others for
// longer.
//
// A rollout's reboot of a control plane takes the same reservation for longer (restart.go). A
// renewal therefore also writes its node's name to etcdRestartMark for etcdRestartTTL, even when
// its node already holds the reservation for a reboot. While the mark exists, completing the reboot
// keeps the reservation, because the renewal's restart may still be to come.
const (
	etcdRestartKey  = "/chalkos/k8s/etcd-restart"
	etcdRestartMark = "/chalkos/k8s/etcd-restart-renewal"
	etcdRestartTTL  = 5 * time.Minute
)

// mayRestartEtcd returns nil once a renewal may restart this node's etcd member. etcd must keep its
// quorum without the member, by the same check as the rollout's etcd-quorum gate before a reboot,
// and the node must have reserved the restart. It returns the lease of the renewal's mark, or 0
// when nothing was reserved. On an error the renewal fails and is tried again later.
//
// A node that is no member may go ahead, and so may one whose member does not answer at all, for
// example because etcd has not started since the boot. Restarting it costs the quorum nothing.
func (k *side) mayRestartEtcd(ctx context.Context) (int64, error) {
	cp, err := k.etcdMember()
	if _, ok := errors.AsType[*Refusal](err); ok {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return 0, fmt.Errorf("waiting for etcd's quorum: %w", err)
	}
	defer cli.Close()
	rctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	members, err := cli.Members(rctx)
	if err != nil {
		// Without a quorum the member may answer and still fail to list the members.
		local := k.localEtcd(cp.cluster)
		sctx, cancel := context.WithTimeout(ctx, cmp.Or(cli.StatusTimeout, 3*time.Second))
		defer cancel()
		if _, serr := cli.Status(sctx, local); serr != nil {
			log.Printf("kubernetes: renewing the control plane's certificates although this node's etcd member does not answer: %v", serr)
			return 0, nil
		}
		return 0, fmt.Errorf("waiting for etcd's quorum: %w", err)
	}
	return reserveEtcdRestart(rctx, cli, members, cli.Health(rctx, members), cp.name, etcdRestartTTL, etcdRestartMark)
}

// restartReservations reads and takes etcd's restart reservation; *etcd.Client is one.
type restartReservations interface {
	Reserved(ctx context.Context, key string) (string, error)
	ReserveLease(ctx context.Context, key, value string, ttl time.Duration, mark string) (string, int64, error)
}

// reserveEtcdRestart returns nil once node may restart its etcd member. etcd must keep its quorum
// without it, counting a member that reserved a restart as down. node then reserves its own restart
// for ttl, and sets mark unless it is "" (etcd.Client.ReserveLease).
//
// With fewer than three voters the quorum is lost with any member, so the restart needs no
// reservation. With more, a reservation that cannot be read holds the restart back. The returned
// lease is 0 when none was granted, for example when node already holds a longer reservation and
// there is no mark.
func reserveEtcdRestart(ctx context.Context, r restartReservations, members []etcd.Member, unhealthy map[uint64]error, node string, ttl time.Duration, mark string) (int64, error) {
	voters := 0
	for _, m := range members {
		if !m.Learner {
			voters++
		}
	}
	restarting := ""
	if voters >= 3 {
		var err error
		if restarting, err = r.Reserved(ctx, etcdRestartKey); err != nil {
			return 0, fmt.Errorf("waiting for etcd's quorum: cannot read etcd's restart reservation: %w", err)
		}
	}
	if retry, message := rollout.KeepsQuorum(rolloutMembers(members, unhealthy, etcd.Member{}, restarting), rollout.QuorumArgs{Node: node, Reboot: true}); retry > 0 {
		return 0, fmt.Errorf("waiting for etcd's quorum: %s", message)
	}
	if voters < 3 {
		return 0, nil
	}
	holder, lease, err := r.ReserveLease(ctx, etcdRestartKey, node, ttl, mark)
	if err != nil {
		return 0, fmt.Errorf("reserve the restart of etcd: %w", err)
	}
	if holder != node {
		return 0, fmt.Errorf("waiting for etcd's quorum: %s holds etcd's restart reservation", cmp.Or(holder, "another control plane"))
	}
	return lease, nil
}

// restartBackoff is the first wait before the control plane's loop starts again after it failed;
// it doubles up to maxRestartBackoff.
const restartBackoff, maxRestartBackoff = 5 * time.Second, time.Minute

// superviseControlPlane runs the control plane's loop. It restarts the loop with backoff when it
// fails, and at once when reloadControlPlane asks for it. Each start reads the materials from the
// unit's credentials.
func (k *side) superviseControlPlane(ctx context.Context, applied func(n int), reload <-chan struct{}) {
	backoff := restartBackoff
	for {
		started := time.Now()
		runCtx, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() { result <- k.runControlPlaneOnce(runCtx, applied) }()
		var err error
		reloaded := false
		select {
		case err = <-result:
		case <-reload:
			reloaded = true
			cancel()
			<-result
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		if reloaded {
			log.Print("kubernetes: the node's share or config changed; starting the control plane's loop again")
			backoff = restartBackoff
			continue
		}
		if err == nil {
			return
		}
		// After a long run this is a new failure, so the backoff starts over.
		if time.Since(started) > maxRestartBackoff {
			backoff = restartBackoff
		}
		log.Printf("kubernetes: the control plane's loop stopped: %v; starting it again in %v", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-reload:
			backoff = restartBackoff
			continue
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxRestartBackoff)
	}
}

func (k *side) runControlPlaneOnce(ctx context.Context, applied func(n int)) error {
	if err := k.state.CheckPrepared(); err != nil {
		return err
	}
	if err := k.replaceForcedEtcd(ctx); err != nil {
		return err
	}
	// A renewal that was interrupted after it replaced the certificates left the static pods on the
	// previous ones, and a bootstrap that failed after its marker left none. If every pod is there
	// and current, this writes nothing, so no pod restarts needlessly.
	if err := k.state.RefreshStaticPods(); err != nil {
		log.Printf("kubernetes: render the static pods: %v", err)
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { k.watchSplit(ctx, share) })
	return k.hooks.ControlPlane(ctx, share, applied)
}

// runControlPlane waits for the local API server, then approves kubelet serving certificates and
// applies the control plane's objects until that succeeds. chalkd's credential exists only in
// memory.
func (k *side) runControlPlane(ctx context.Context, share kpki.Secrets, applied func(n int)) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	c, err := k.cluster()
	if err != nil {
		return err
	}
	cred := newCredential(share, time.Now)
	// Issue one certificate up front, so that materials that cannot issue fail the loop early.
	if _, err := cred.GetClientCertificate(nil); err != nil {
		return fmt.Errorf("issue chalkd's client certificate: %w", err)
	}
	wg.Go(func() { cred.renew(ctx) })
	cfg, err := cred.restConfig(c.LocalAPIServer())
	if err != nil {
		return err
	}
	return k.serveControlPlane(ctx, c, cfg, applied)
}

// serveControlPlane runs until ctx ends. Once the API server is ready it approves kubelet serving
// certificates. Independently of that, it applies the control plane's objects until that succeeds.
// Objects that fail, such as an Addon document's, therefore do not keep kubelets from their
// certificates.
func (k *side) serveControlPlane(ctx context.Context, c k8s.Cluster, cfg *rest.Config, applied func(n int)) error {
	// The function only returns once ctx ended, which also ends the approver.
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		err := kapply.WaitReady(ctx, cfg)
		switch {
		case err == nil:
			k.hooks.Approve(ctx, c, cfg)
		case ctx.Err() == nil:
			log.Printf("kubernetes: approve kubelet serving certificates: %v", err)
		}
	})
	for {
		n, err := k.applyOnce(ctx, c, cfg)
		if err == nil {
			log.Printf("kubernetes: applied %s", strs.Count(n, "object"))
			applied(n)
			break
		}
		log.Printf("kubernetes: %v; retrying", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// approveServing runs until ctx ends. It approves kubelet serving certificates of cluster c,
// enforces the admission policy for retired names and labels the node's own Node.
func (k *side) approveServing(ctx context.Context, c k8s.Cluster, cfg *rest.Config) {
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Printf("kubernetes: approve kubelet serving certificates: %v", err)
		return
	}
	a := &kapply.Approver{Client: client, Cluster: c}
	if n, err := k8s.ReadNode(k.state.NodeFile); err == nil {
		a.Node = n.Name
	} else {
		log.Printf("kubernetes: the node's name for its control-plane label: %v", err)
	}
	a.Run(ctx, 10*time.Second)
}

func (k *side) applyOnce(ctx context.Context, c k8s.Cluster, cfg *rest.Config) (int, error) {
	if err := kapply.WaitReady(ctx, cfg); err != nil {
		return 0, err
	}
	// etcd now holds the cluster's data. From here on, an empty data directory means data loss.
	if err := k.state.MarkEtcdInitialised(time.Now()); err != nil {
		return 0, fmt.Errorf("record that etcd is initialised: %w", err)
	}
	objects, err := k.hooks.Objects(c)
	if err != nil {
		return 0, err
	}
	// The admission policy for retired names is not one of these objects. The approver applies it
	// whenever the list changes and retries it separately, so a failing policy does not hold back
	// the add-ons.
	a, err := kapply.NewApplier(cfg)
	if err != nil {
		return 0, err
	}
	if err := a.Apply(ctx, objects); err != nil {
		return 0, err
	}
	return len(objects), nil
}

// objects returns chalkos's add-ons for the cluster, followed by the objects of the node's Addon
// documents.
func (k *side) objects(c k8s.Cluster) ([]map[string]any, error) {
	objects, err := addons.Render(c)
	if err != nil {
		return nil, fmt.Errorf("render chalkos's add-ons: %w", err)
	}
	docs, err := k.hooks.Addons()
	if err != nil {
		return nil, fmt.Errorf("read the Addon documents: %w", err)
	}
	extra, err := translate.AddonObjects(docs)
	if err != nil {
		return nil, err
	}
	return append(objects, extra...), nil
}

// splitInterval is how often the node's etcd cluster is compared with the other control planes'.
const splitInterval = time.Minute

// watchSplit checks until ctx ends whether the node's etcd member and the other control planes'
// members belong to the same cluster, and reports a difference in the node's status. It does not
// repair a split, because the operator has to decide which cluster's data to keep. On the same tick
// it releases the restart reservation of a renewal once the restart is over.
func (k *side) watchSplit(ctx context.Context, share kpki.Secrets) {
	for {
		split, err := k.checkSplit(ctx, share)
		// A check that could not tell keeps the previous result.
		if err == nil {
			msg := ""
			if split != nil {
				msg = split.Error()
			}
			k.mu.Lock()
			changed := k.split != msg
			k.split = msg
			k.mu.Unlock()
			if changed && msg != "" {
				log.Printf("kubernetes: %s", msg)
			}
		}
		k.releaseRenewal(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(splitInterval):
		}
	}
}

// checkSplit asks the etcd members of this node and the other control planes which cluster they
// belong to. The split is nil when they agree.
func (k *side) checkSplit(ctx context.Context, share kpki.Secrets) (*etcd.SplitError, error) {
	c, err := k.cluster()
	if err != nil {
		return nil, err
	}
	ips, err := k.state.ReadNodeIPs()
	if err != nil {
		return nil, err
	}
	others, err := k.hooks.EtcdEndpoints(ctx, c, share, ips)
	if err != nil {
		return nil, err
	}
	cli, err := k.dialEtcd(c, share)
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	rctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	answered, err := cli.OneCluster(rctx, append([]string{k.localEtcd(c)}, others...))
	if split, ok := errors.AsType[*etcd.SplitError](err); ok {
		return split, nil
	}
	if err != nil {
		return nil, err
	}
	if answered[0] != k.localEtcd(c) {
		return nil, errors.New("the node's etcd member did not answer")
	}
	return nil, nil
}
