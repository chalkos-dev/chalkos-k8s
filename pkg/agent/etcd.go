package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/url"
	"slices"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
)

// controlPlaneNode is what a request to a control-plane node reads from it.
type controlPlaneNode struct {
	cluster k8s.Cluster
	name    string
	share   kpki.Secrets
}

// controlPlane checks that the node is a control plane and reads its cluster, name and materials.
func (k *side) controlPlane() (controlPlaneNode, error) {
	c, err := k.cluster()
	if err != nil {
		return controlPlaneNode{}, err
	}
	if c.Kind != k8s.KindControlPlane {
		return controlPlaneNode{}, refuse(ReasonNotControlPlane, "the node is a worker; ask a control-plane node")
	}
	n, err := k8s.ReadNode(k.state.NodeFile)
	if err != nil {
		return controlPlaneNode{}, fmt.Errorf("%w", err)
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return controlPlaneNode{}, fmt.Errorf("%w", err)
	}
	return controlPlaneNode{cluster: c, name: n.Name, share: share}, nil
}

// etcdMember checks that the node is an etcd member and reads its cluster, name and materials.
func (k *side) etcdMember() (controlPlaneNode, error) {
	cp, err := k.controlPlane()
	if err != nil {
		return controlPlaneNode{}, err
	}
	switch m, _, err := k.state.ReadMembership(); {
	case err != nil:
		return controlPlaneNode{}, fmt.Errorf("%w", err)
	case m != knode.MembershipBootstrapped:
		return controlPlaneNode{}, refuse(ReasonNotEtcdMember, "the node is not an etcd member; ask another control-plane node")
	}
	return cp, nil
}

// mayBeMember reports whether the node is or may be an etcd member: it was bootstrapped, started
// joining, or still has what an earlier membership left behind.
func mayBeMember(m knode.Membership, l knode.Leftovers) bool {
	return m == knode.MembershipBootstrapped || m == knode.MembershipJoining || holdsMembership(l)
}

// holdsMembership reports whether the node still has anything an etcd membership leaves behind.
func holdsMembership(l knode.Leftovers) bool { return l.InitialCluster || l.Pinned || l.EtcdData }

// dialEtcd connects to the endpoints with chalkd's etcd credential. Without endpoints it connects
// to the node's own member.
func (k *side) dialEtcd(c k8s.Cluster, share kpki.Secrets, endpoints ...string) (*etcd.Client, error) {
	if len(endpoints) == 0 {
		endpoints = []string{k.localEtcd(c)}
	}
	cred, err := newEtcdCredential(share, time.Now)
	if err != nil {
		return nil, err
	}
	tlsConfig, err := cred.tlsConfig()
	if err != nil {
		return nil, err
	}
	cli, err := etcd.Dial(endpoints, tlsConfig)
	if err != nil {
		return nil, err
	}
	cli.StatusTimeout = k.timing.EtcdStatusTimeout
	cli.RetryInterval = k.timing.EtcdRetry
	cli.Logf = k.hooks.EtcdLogf
	return cli, nil
}

// ownMember finds the node's own member among members with etcd.Self, using the peer URL of the
// node's pinned address.
func (k *side) ownMember(members []etcd.Member, name string) (etcd.Member, bool, error) {
	pin, err := k.state.ReadPin()
	if err != nil {
		return etcd.Member{}, false, err
	}
	peerURL := ""
	if pin != nil {
		peerURL = k8s.EtcdPeerURL(pin[0])
	}
	m, ok := etcd.Self(members, name, peerURL)
	return m, ok, nil
}

// leaveEndpoints returns the endpoints of the node's own etcd member and of the other control
// planes' members that the API server lists. The others still answer once the node's member is
// removed.
func (k *side) leaveEndpoints(ctx context.Context, c k8s.Cluster, share kpki.Secrets) []string {
	endpoints := []string{k.localEtcd(c)}
	// If the addresses cannot be read, the node's own member is listed twice, which does no harm.
	ips, _ := k.state.ReadNodeIPs()
	rctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	others, err := k.hooks.EtcdEndpoints(rctx, c, share, ips)
	if err != nil {
		log.Printf("kubernetes: leaving etcd through the node's own member alone: %v", err)
		return endpoints
	}
	return append(endpoints, others...)
}

// leaveEtcd removes the node's member through the other members, then finishes the leave. leader is
// the name of the member that takes over etcd's leadership, as in EtcdLeaveRequest.leader.
func (k *side) leaveEtcd(ctx context.Context, cp controlPlaneNode, bootstrapped, force bool, leader string) error {
	c, name, share := cp.cluster, cp.name, cp.share
	// If the leave is refused or fails, the node takes part in the VIP election again, and the loops
	// it stopped are started again.
	restart := false
	defer func() {
		if restart {
			k.startLoops()
		}
	}()
	stop := func() {
		// The VIPs must be released before the node leaves, even when the request is cancelled.
		k.stopLoops(context.WithoutCancel(ctx))
		k.releaseVIP(context.WithoutCancel(ctx), c)
		restart = true
	}
	// The join's loop holds the membership lock while it waits for etcd, so stop it first. A
	// bootstrapped node keeps its loops and the VIPs until the leave passed the quorum check.
	if !bootstrapped {
		stop()
	}
	k.membership.Lock()
	defer k.membership.Unlock()
	// Resume before the lock is released. Otherwise another leave could release the VIPs first, and
	// the resume would then end that one's stand-down.
	defer func() {
		if restart {
			k.resumeVIP(context.WithoutCancel(ctx), c)
		}
	}()

	endpoints := k.leaveEndpoints(ctx, c, share)
	cli, err := k.dialEtcd(c, share, endpoints...)
	if err != nil {
		return err
	}
	defer cli.Close()
	rctx, cancel := k.etcdRequest(ctx)
	answered, err := cli.OneCluster(rctx, endpoints)
	cancel()
	if _, ok := errors.AsType[*etcd.SplitError](err); ok {
		return refuse(ReasonEtcdSplit, "%v", err)
	}
	if err != nil {
		return err
	}
	cli.SetEndpoints(answered...)
	rctx, cancel = k.etcdRequest(ctx)
	members, err := cli.Members(rctx)
	cancel()
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	self, ok, err := k.ownMember(members, name)
	if err != nil {
		return err
	}
	if ok {
		// When the own member of a bootstrapped node does not answer, only a forced leave goes
		// through the other members. The member may be healthy but cut off, or unable to run, for
		// example without its pinned address.
		if bootstrapped && !force && !slices.Contains(answered, k.localEtcd(c)) {
			return refuse(ReasonMemberSilent, "this node's etcd member %s does not answer at %s; pass --through-others to remove it through the other members, as when the node lost its pinned address", self, k.localEtcd(c))
		}
		rctx, cancel := k.etcdRequest(ctx)
		err := etcd.CheckQuorum(members, cli.Health(rctx, members), self.ID)
		cancel()
		if err != nil {
			return refuse(ReasonQuorum, "%v", err)
		}
		// Remove the member through the other voters, because this one stops as soon as it is
		// removed.
		var others []string
		for _, m := range members {
			if m.ID != self.ID && !m.Learner {
				others = append(others, m.ClientURLs...)
			}
		}
		if len(others) == 0 {
			return fmt.Errorf("etcd has no other voter to remove %s through", self)
		}
		remover, err := k.dialEtcd(c, share, others...)
		if err != nil {
			return err
		}
		defer remover.Close()
		// Release the VIPs first, while the node is still a healthy member.
		stop()
		rctx, cancel = k.etcdRequest(ctx)
		err = remover.Remove(rctx, self.ID, false, leader)
		cancel()
		if err != nil {
			return err
		}
		log.Printf("kubernetes: removed this node's etcd member %s", self)
	} else {
		// An operator removed the member, for example while the node was joining.
		log.Print("kubernetes: etcd has no member of this node any more")
		stop()
	}
	restart = false
	return k.finishLeave(ctx, c, name)
}

// finishLeave runs the local steps of a leave once etcd no longer lists the node as a member. It
// marks the node as left, stops its control plane and etcd, and deletes what the membership left
// behind. The caller holds the membership lock.
func (k *side) finishLeave(ctx context.Context, c k8s.Cluster, node string) error {
	// A renewal of the control plane's certificates renders the static pods while it holds this
	// lock. Taking it waits for a running renewal. Later ones see that the node left and render
	// nothing.
	unlock, err := k.state.LockPKI(ctx)
	if err != nil {
		return fmt.Errorf("the node left etcd, but stopping its control plane failed: %w", err)
	}
	defer unlock()
	// Write the marker first. From here on the node counts as no member, whatever files it still
	// has.
	if err := k.state.MarkLeft(time.Now()); err != nil {
		return fmt.Errorf("the node left etcd, but recording it failed: %w", err)
	}
	if err := k.state.RemoveStaticPods(); err != nil {
		return fmt.Errorf("the node left etcd, but stopping its control plane failed: %w", err)
	}
	if err := k.hooks.EtcdStopped(ctx, c); err != nil {
		return fmt.Errorf("the node left etcd, but its etcd did not stop: %w; its data stays in %s until chalkctl k8s etcd-leave --node %s runs again", err, k.state.EtcdData, node)
	}
	// The control plane's loop, which would stop an etcd that a recovery left, does not run any more.
	if err := k.state.ForcedEtcdStopped(); err != nil {
		return fmt.Errorf("the node left etcd: %w", err)
	}
	if err := k.state.RemoveEtcdData(); err != nil {
		return fmt.Errorf("the node left etcd, but deleting its etcd data failed: %w", err)
	}
	if err := k.state.ClearMembership(); err != nil {
		return fmt.Errorf("the node left etcd: %w", err)
	}
	log.Print("kubernetes: the node left etcd; reinstall it to join the cluster again")
	return nil
}

// etcdStopped waits until the node's etcd no longer listens. The kubelet stops it once its static
// pod is gone.
func etcdStopped(ctx context.Context, c k8s.Cluster) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	u, err := url.Parse(c.LocalEtcd())
	if err != nil {
		return err
	}
	addr := u.Host
	return poll.UntilDone(ctx, "", time.Second, func(ctx context.Context) error {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
		if err != nil && ctx.Err() == nil {
			return nil
		}
		if err == nil {
			conn.Close()
		}
		return fmt.Errorf("etcd still listens on %s", addr)
	})
}

// errNoCluster refuses a request on a node whose config has no Kubernetes cluster for its image.
var errNoCluster = knode.ErrNoCluster

// cluster reads the node's cluster file. It returns errNoCluster when the file does not exist.
func (k *side) cluster() (k8s.Cluster, error) {
	c, err := k8s.ReadCluster(k.state.Cluster)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return k8s.Cluster{}, errNoCluster
	case err != nil:
		return k8s.Cluster{}, fmt.Errorf("%w", err)
	}
	return c, nil
}
