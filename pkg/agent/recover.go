package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

const (
	// recoverForceTimeout is how long the forced etcd may take to start with this node as its only
	// member, and then the normal one. It includes the kubelet's start of the pod.
	recoverForceTimeout = 3 * time.Minute
	// recoverLockTimeout is how long a recovery waits for a preparation or renewal that writes the
	// control plane's files.
	recoverLockTimeout = time.Minute
	// recoverStopTimeout bounds one stop of the control plane, including the kubelet's restart.
	recoverStopTimeout = 5 * time.Minute
	// kubeletRestartTimeout bounds the kubelet's restart in it. The kubelet waits for a preparation,
	// which waits for the lock that the recovery holds, so a delivery can block both.
	kubeletRestartTimeout = 90 * time.Second
	// recoverReported is how long a failed recovery waits for a request that reports its error.
	// Later requests start a new one.
	recoverReported = time.Minute
	// memberDialTimeout is how long the check for a lost member waits for a connection.
	memberDialTimeout = 3 * time.Second
	// quorumTimeout is how long the check for a quorum waits for etcd.
	quorumTimeout = 10 * time.Second
)

// RecoverRequest is the body of POST /etcd/recover; see EtcdRecover.
type RecoverRequest struct {
	Lost []string `json:"lost"`
}

// RecoverAnswer is the answer to POST /etcd/recover: the node's member, which is the only one now,
// the ID of its etcd cluster, which did not change, and the members the recovery removed.
type RecoverAnswer struct {
	Member    EtcdMember   `json:"member"`
	ClusterID string       `json:"clusterId"`
	Removed   []EtcdMember `json:"removed"`
}

// etcdRecovery is a recovery of etcd that runs or ended. The agent keeps the last one in memory only.
type etcdRecovery struct {
	lost []string
	// done is closed once the recovery ended. The other fields but step are set before that.
	done   chan struct{}
	answer RecoverAnswer
	err    error
	ended  time.Time
	// step is what the recovery is doing. reported is set once a request returned err. side.mu
	// guards both.
	step     string
	reported bool
}

func (r *etcdRecovery) running() bool {
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// errKubeletRestart is a stop of the control plane that failed before any pod was stopped.
var errKubeletRestart = errors.New("restart the kubelet")

// recoveryPlan is what the checks before a recovery found: the node, its own member, the ID of its
// cluster and the lost members.
type recoveryPlan struct {
	node      controlPlaneNode
	clusterID uint64
	self      etcd.Member
	others    []etcd.Member
}

// EtcdRecover makes the node's etcd a cluster with only this node as a member, after the others
// were lost for good and etcd has no quorum. The data, the member's ID and the cluster's ID stay.
// lost has to name every other member, by name or ID. It is the operator's confirmation that none
// of them comes back: if one still ran behind a network partition, there would be two clusters.
//
// The recovery runs in the background, because it takes longer than a request. A request that ends
// first gets a temporary error with the current step, and the next one waits for the same recovery.
func (a *Agent) EtcdRecover(ctx context.Context, lost []string) (RecoverAnswer, error) {
	k := a.k
	wait, cancel := context.WithTimeout(ctx, k.timing.RecoverWait)
	defer cancel()
	cp, err := k.controlPlane()
	if err != nil {
		return RecoverAnswer{}, err
	}
	lost = slices.Compact(slices.Sorted(slices.Values(lost)))
	r, err := k.recoveryFor(wait, cp, lost)
	if err != nil {
		return RecoverAnswer{}, err
	}
	select {
	case <-r.done:
	case <-wait.Done():
		k.mu.Lock()
		defer k.mu.Unlock()
		return RecoverAnswer{}, fmt.Errorf("the node is recovering etcd: %s", r.step)
	}
	k.mu.Lock()
	r.reported = true
	k.mu.Unlock()
	return r.answer, r.err
}

// recoveryFor returns the recovery that a request for lost waits for: the one that runs, one that
// failed and was not reported yet, or a new one.
func (k *side) recoveryFor(ctx context.Context, cp controlPlaneNode, lost []string) (*etcdRecovery, error) {
	k.mu.Lock()
	last := k.recovering
	k.mu.Unlock()
	if last != nil {
		same := slices.Equal(last.lost, lost)
		switch {
		case last.running() && same:
			return last, nil
		case last.running():
			return nil, refuse(ReasonLostMembers, "the node is already recovering etcd without %s", strs.And(last.lost))
		case same && last.err != nil && k.unreported(last):
			return last, nil
		}
	}
	// A leave or a bootstrap holds the lock too. The recovery keeps it until it ended.
	if !k.membership.TryLock() {
		return nil, errors.New("the node's etcd membership is changing; try again later")
	}
	k.mu.Lock()
	last = k.recovering
	k.mu.Unlock()
	plan, err := k.planRecovery(ctx, cp, lost)
	if err != nil {
		k.membership.Unlock()
		if last != nil && last.err == nil && slices.Equal(last.lost, lost) && isRefusal(err, ReasonOwnMember) {
			// The last recovery did this, but the request that waited for it did not get its answer.
			return last, nil
		}
		return nil, err
	}
	r := &etcdRecovery{lost: lost, done: make(chan struct{}), step: "starting"}
	k.mu.Lock()
	defer k.mu.Unlock()
	// stop ends life before it locks mu and then waits for the background, so it waits for every
	// recovery that starts here.
	if k.life.Err() != nil {
		k.membership.Unlock()
		return nil, errors.New("the node's agent is stopping; try again later")
	}
	k.recovering = r
	k.background.Go(func() {
		defer k.membership.Unlock()
		k.runRecovery(k.life, r, plan)
	})
	return r, nil
}

// unreported reports whether the ended recovery r has a recent error that no request returned yet.
func (k *side) unreported(r *etcdRecovery) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return !r.reported && time.Since(r.ended) < recoverReported
}

func isRefusal(err error, reason string) bool {
	r, ok := errors.AsType[*Refusal](err)
	return ok && r.Reason == reason
}

// planRecovery checks that etcd lost its quorum and that nothing of the other members answers, and
// refuses a recovery otherwise. The caller holds the membership lock.
func (k *side) planRecovery(ctx context.Context, cp controlPlaneNode, lost []string) (recoveryPlan, error) {
	switch m, leftovers, err := k.state.ReadMembership(); {
	case err != nil:
		return recoveryPlan{}, err
	case m == knode.MembershipLeft:
		return recoveryPlan{}, refuse(ReasonLeftEtcd, "the node left etcd; recover etcd on another control plane")
	case m != knode.MembershipBootstrapped:
		return recoveryPlan{}, refuse(ReasonNotEtcdMember, "the node is not an etcd member; recover etcd on another control plane")
	case leftovers.EtcdDataMissing:
		return recoveryPlan{}, refuse(ReasonNotEtcdMember, "%v; recover etcd on another control plane", knode.ErrEtcdDataMissing)
	}
	if err := k.state.CheckPrepared(); err != nil {
		return recoveryPlan{}, err
	}
	switch forced, err := k.state.ForcedEtcd(); {
	case err != nil:
		return recoveryPlan{}, err
	case forced:
		return recoveryPlan{}, fmt.Errorf("etcd still runs with --%s after an interrupted recovery; the agent starts it without the flag", knode.ForceNewClusterFlag)
	}
	for name := range cp.cluster.ExtraArgs["etcd"] {
		if k8s.FlagName(name) == knode.ForceNewClusterFlag {
			return recoveryPlan{}, refuse(ReasonRefused, "remove %s from etcd's extraArgs first; with it, every restart of etcd removes the members that joined later", name)
		}
	}
	p := recoveryPlan{node: cp}
	members, err := k.peerMembers(ctx, cp, &p.clusterID)
	if err != nil {
		return recoveryPlan{}, err
	}
	self, ok, err := k.ownMember(members, cp.name)
	switch {
	case err != nil:
		return recoveryPlan{}, err
	case !ok:
		return recoveryPlan{}, refuse(ReasonNotEtcdMember, "etcd has no member of this node any more; recover etcd on another control plane")
	case self.Learner:
		return recoveryPlan{}, refuse(ReasonLearner, "this node's etcd member is a learner, which may lack data; recover etcd on another control plane")
	}
	p.self = self
	for _, m := range members {
		if m.ID != self.ID {
			p.others = append(p.others, m)
		}
	}
	slices.SortFunc(p.others, func(a, b etcd.Member) int { return strings.Compare(a.String(), b.String()) })
	if len(p.others) == 0 {
		return recoveryPlan{}, refuse(ReasonOwnMember, "etcd already runs with this node as its only member; there is nothing to recover")
	}
	if err := k.withoutQuorum(ctx, cp); err != nil {
		return recoveryPlan{}, err
	}
	if err := k.membersSilent(ctx, cp, p.others); err != nil {
		return recoveryPlan{}, err
	}
	return p, checkLost(p.others, lost)
}

// peerMembers returns the members as the node's own member lists them at its peer port, and sets
// clusterID to the cluster's ID.
func (k *side) peerMembers(ctx context.Context, cp controlPlaneNode, clusterID *uint64) ([]etcd.Member, error) {
	peerURL := k.o.LocalEtcdPeer
	if peerURL == "" {
		pin, err := k.state.ReadPin()
		if err != nil {
			return nil, err
		}
		if len(pin) == 0 {
			return nil, errors.New("the node has no pinned address")
		}
		peerURL = k8s.EtcdPeerURL(pin[0])
	}
	cred, err := newEtcdCredential(cp.share, time.Now)
	if err != nil {
		return nil, err
	}
	tlsConfig, err := cred.tlsConfig()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, quorumTimeout)
	defer cancel()
	id, members, err := etcd.PeerMembers(ctx, peerURL, tlsConfig)
	if err != nil {
		// Without a quorum etcd never becomes ready, so the kubelet restarts it now and then.
		return nil, fmt.Errorf("this node's etcd does not answer: %w", err)
	}
	*clusterID = id
	return members, nil
}

// withoutQuorum refuses a recovery while etcd has a quorum: it answers a request that needs one, or
// the node's member knows a leader.
func (k *side) withoutQuorum(ctx context.Context, cp controlPlaneNode) error {
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return err
	}
	defer cli.Close()
	rctx, cancel := context.WithTimeout(ctx, quorumTimeout)
	defer cancel()
	var leader uint64
	var wg sync.WaitGroup
	wg.Go(func() {
		if st, err := cli.Status(rctx, k.localEtcd(cp.cluster)); err == nil {
			leader = st.Leader
		}
	})
	_, err = cli.Members(rctx)
	wg.Wait()
	if err == nil || leader != 0 {
		return refuse(ReasonQuorum, "etcd still has a quorum; chalkctl k8s etcd-remove-member removes a lost member")
	}
	// A check that was cut short proves nothing.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check that etcd has no quorum: %w", err)
	}
	return nil
}

// membersSilent refuses a recovery if one of the other members accepts a connection, or if an API
// server is ready at the cluster's endpoint. This node's own is not ready without a quorum. A
// member that runs without a quorum accepts connections too.
func (k *side) membersSilent(ctx context.Context, cp controlPlaneNode, others []etcd.Member) error {
	type target struct {
		member etcd.Member
		addr   string
	}
	var targets []target
	for _, m := range others {
		for _, raw := range slices.Concat(m.PeerURLs, m.ClientURLs) {
			u, err := url.Parse(raw)
			if err != nil {
				return fmt.Errorf("the URL of the etcd member %s: %w", m, err)
			}
			targets = append(targets, target{m, u.Host})
		}
	}
	answers := make([]bool, len(targets))
	ready := false
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			conn, err := (&net.Dialer{Timeout: memberDialTimeout}).DialContext(ctx, "tcp", t.addr)
			if err == nil {
				conn.Close()
				answers[i] = true
			}
		})
	}
	wg.Go(func() { ready = k.hooks.EndpointReady(ctx, cp.cluster, cp.share) })
	wg.Wait()
	// A check that was cut short proves nothing.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check that the other etcd members are gone: %w", err)
	}
	if i := slices.Index(answers, true); i >= 0 {
		return refuse(ReasonMemberAnswers, "the etcd member %s still answers at %s; power its machine off for good, or bring it back", targets[i].member, targets[i].addr)
	}
	if ready {
		return refuse(ReasonMemberAnswers, "an API server is ready at %s, so another control plane still runs with a quorum", cp.cluster.Endpoint)
	}
	return nil
}

// checkLost refuses a recovery unless lost names exactly the other members, each by name or ID.
func checkLost(others []etcd.Member, lost []string) error {
	missing := slices.Clone(others)
	unknown := false
	for _, nameOrID := range lost {
		found, ok := lostMember(others, nameOrID)
		if !ok {
			unknown = true
			continue
		}
		missing = slices.DeleteFunc(missing, func(m etcd.Member) bool { return m.ID == found.ID })
	}
	if len(missing) == 0 && !unknown {
		return nil
	}
	names := make([]string, len(others))
	for i, m := range others {
		names[i] = m.Name
		if found, ok := lostMember(others, m.Name); !ok || found.ID != m.ID {
			names[i] = fmt.Sprintf("%x", m.ID)
		}
	}
	return refuse(ReasonLostMembers, "etcd's other members are %s, and --lost has to name each of them and no other: --lost %s", strs.And(names), strings.Join(names, ","))
}

// lostMember returns the one member with the name or else the ID, which is in hex as for etcd.Find.
// etcd does not keep names unique, although a join refuses one that a member has. A name that several
// members have stands for none of them, so that each member is confirmed on its own.
func lostMember(others []etcd.Member, nameOrID string) (etcd.Member, bool) {
	// A member that never started has no name, so an empty one must not match it.
	if nameOrID == "" {
		return etcd.Member{}, false
	}
	named := func(m etcd.Member) bool { return m.Name == nameOrID }
	if i := slices.IndexFunc(others, named); i >= 0 {
		return others[i], !slices.ContainsFunc(others[i+1:], named)
	}
	id, err := strconv.ParseUint(nameOrID, 16, 64)
	if err != nil {
		return etcd.Member{}, false
	}
	i := slices.IndexFunc(others, func(m etcd.Member) bool { return m.ID == id })
	if i < 0 {
		return etcd.Member{}, false
	}
	return others[i], true
}

// runRecovery runs the recovery r and records how it ended. ctx ends when the agent stops.
func (k *side) runRecovery(ctx context.Context, r *etcdRecovery, p recoveryPlan) {
	log.Printf("kubernetes: recovering etcd without %s", strs.Join(p.others, ", "))
	err := k.recoverEtcd(ctx, r, p)
	if err == nil {
		r.answer = RecoverAnswer{Member: memberOf(p.self, nil, p.self.ID), ClusterID: fmt.Sprintf("%016x", p.clusterID)}
		for _, m := range p.others {
			r.answer.Removed = append(r.answer.Removed, memberOf(m, nil, 0))
		}
		log.Printf("kubernetes: etcd runs with this node as its only member; removed %s", strs.Join(p.others, ", "))
	} else {
		log.Printf("kubernetes: recovering etcd: %v", err)
		if _, ok := errors.AsType[*Refusal](err); !ok {
			// A temporary error would make chalkctl start over on its own.
			err = refuse(ReasonRecoveryFailed, "%v", err)
		}
		r.err = err
	}
	r.ended = time.Now()
	close(r.done)
	if r.err != nil {
		// When the control plane's loop starts, it replaces an etcd that still runs with the flag and
		// renders static pods that are missing.
		k.reloadControlPlane()
	}
}

// recoverEtcd stops the control plane, runs etcd alone with --force-new-cluster until this node is
// its only member, and then starts the control plane again without the flag.
//
// From before the forced etcd starts until it has stopped, its marker keeps everything from writing
// the usual static pods, also after a failure. No API server runs until then, so no node can join and
// be removed again by a restart of that etcd. If the agent dies, the next one finds the marker, stops
// that etcd and writes the pods (replaceForcedEtcd). If the node reboots, the marker is gone and the
// preparation writes them. In both cases the operator runs the recovery again if etcd still has no
// quorum.
//
// The caller holds the membership lock.
func (k *side) recoverEtcd(ctx context.Context, r *etcdRecovery, p recoveryPlan) error {
	step := func(format string, args ...any) {
		s := fmt.Sprintf(format, args...)
		log.Printf("kubernetes: recovering etcd: %s", s)
		k.mu.Lock()
		r.step = s
		k.mu.Unlock()
	}
	step("waiting for the lock on the control plane's files")
	lctx, cancel := context.WithTimeout(ctx, recoverLockTimeout)
	unlock, err := k.state.LockPKI(lctx)
	cancel()
	if err != nil {
		return err
	}
	// While the lock is held, nothing else renders the static pods.
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	if forced, err := k.forceEtcd(ctx, step, p); err != nil {
		if forced {
			err = fmt.Errorf("%w; etcd may already have removed %s, so never start their old disks again, and run the recovery again", err, strs.Join(p.others, ", "))
		}
		if ctx.Err() != nil {
			// The agent stops. The next one renders the pods.
			return err
		}
		step("starting the control plane again after a failure: %v", err)
		// If the kubelet does not restart, another try would block a preparation that it waits for even
		// longer.
		if _, refused := errors.AsType[*Refusal](err); !refused && !errors.Is(err, errKubeletRestart) {
			if stopErr := k.stopControlPlane(ctx, p.node.cluster); stopErr != nil {
				log.Printf("kubernetes: recovering etcd: %v", stopErr)
			}
		}
		switch renderErr := k.state.RenderStaticPods(); {
		case errors.Is(renderErr, knode.ErrForcedEtcd):
			// The control plane's loop goes on with replaceForcedEtcd.
			return fmt.Errorf("%w; the node's control plane is stopped until the agent has stopped the etcd with --%s, which it keeps trying", err, knode.ForceNewClusterFlag)
		case renderErr != nil:
			// Not a refusal any more, whatever err is: the node is worse off than before.
			return fmt.Errorf("%v; the node's control plane is stopped, because its static pods could not be written again: %w", err, renderErr)
		}
		return err
	}
	step("starting the control plane")
	if err := k.state.RenderStaticPods(); err != nil {
		return fmt.Errorf("etcd has this node as its only member now, but its control plane did not start: %w", err)
	}
	unlock()
	step("waiting for etcd")
	// From here on other control planes can join.
	if err := k.waitMember(ctx, p, func(members []*etcdserverpb.Member) bool {
		return !slices.ContainsFunc(members, func(m *etcdserverpb.Member) bool {
			return slices.ContainsFunc(p.others, func(lost etcd.Member) bool { return lost.ID == m.ID })
		})
	}); err != nil {
		return fmt.Errorf("etcd has this node as its only member now, but does not answer yet; chalkctl status shows when it does: %w", err)
	}
	return nil
}

// forceEtcd makes the node etcd's only member and leaves the control plane stopped. forced reports
// whether etcd may have started with --force-new-cluster, which removes the other members at once.
func (k *side) forceEtcd(ctx context.Context, step func(string, ...any), p recoveryPlan) (forced bool, err error) {
	step("stopping the control plane")
	if err := k.stopControlPlane(ctx, p.node.cluster); err != nil {
		return false, err
	}
	// The stop took a while. Another control plane may have come back.
	if err := k.membersSilent(ctx, p.node, p.others); err != nil {
		return false, err
	}
	step("starting etcd with this node as its only member")
	if err := k.state.RenderForcedEtcd(); err != nil {
		return false, err
	}
	if err := k.waitMember(ctx, p, func(members []*etcdserverpb.Member) bool { return len(members) == 1 }); err != nil {
		return true, fmt.Errorf("start etcd with this node as its only member: %w", err)
	}
	step("stopping etcd to start it without --%s", knode.ForceNewClusterFlag)
	return true, k.stopControlPlane(ctx, p.node.cluster)
}

// replaceForcedEtcd stops an etcd that may still run with --force-new-cluster and renders the static
// pods without the flag. It is what a recovery leaves whose agent died or could not stop that etcd.
// The kubelet replaces its pod only once it has read its pods from the API server. After an error the
// control plane's loop calls it again. Until it succeeds, nothing renders static pods and the node is
// busy.
func (k *side) replaceForcedEtcd(ctx context.Context) error {
	if forced, err := k.state.ForcedEtcd(); err != nil || !forced {
		return err
	}
	cp, err := k.controlPlane()
	if err != nil {
		return err
	}
	// A recovery of this agent holds the lock while its forced etcd runs.
	lctx, cancel := context.WithTimeout(ctx, recoverLockTimeout)
	unlock, err := k.state.LockPKI(lctx)
	cancel()
	if err != nil {
		return err
	}
	defer unlock()
	if forced, err := k.state.ForcedEtcd(); err != nil || !forced {
		return err
	}
	log.Printf("kubernetes: etcd still runs with --%s after an interrupted recovery; starting it without the flag", knode.ForceNewClusterFlag)
	if err := k.stopControlPlane(ctx, cp.cluster); err != nil {
		return err
	}
	return k.state.RenderStaticPods()
}

// stopControlPlane removes the static pods and stops them. The kubelet cannot do this alone: after
// a restart, it neither stops nor replaces a static pod until it has read its pods from the API
// server once, and without a quorum there is none. A kubelet that starts without the manifests does
// not know the pods and leaves them alone, so they can be stopped through containerd. After that, no
// etcd with --force-new-cluster runs, and none can start.
func (k *side) stopControlPlane(ctx context.Context, c k8s.Cluster) error {
	ctx, cancel := context.WithTimeout(ctx, recoverStopTimeout)
	defer cancel()
	// The kubelet's restart would fail and leave the manifests removed.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := k.state.RemoveStaticPods(); err != nil {
		return fmt.Errorf("remove the static pods: %w", err)
	}
	rctx, cancelRestart := context.WithTimeout(ctx, kubeletRestartTimeout)
	defer cancelRestart()
	if err := k.hooks.RestartKubelet(rctx); err != nil {
		return fmt.Errorf("%w: %w", errKubeletRestart, err)
	}
	if err := k.hooks.StopStaticPods(ctx); err != nil {
		return fmt.Errorf("stop the control plane: %w", err)
	}
	if err := k.hooks.EtcdStopped(ctx, c); err != nil {
		return err
	}
	return k.state.ForcedEtcdStopped()
}

// waitMember waits until etcd answers with the node's member as a voter and the IDs from before the
// recovery. It fails at once if want does not accept the list of members.
func (k *side) waitMember(ctx context.Context, p recoveryPlan, want func(members []*etcdserverpb.Member) bool) error {
	ctx, cancel := context.WithTimeout(ctx, recoverForceTimeout)
	defer cancel()
	return poll.UntilDone(ctx, "", k.timing.Poll, func(ctx context.Context) error {
		rctx, cancel := context.WithTimeout(ctx, quorumTimeout)
		defer cancel()
		// A client that could not connect waits longer before each new attempt, up to two minutes. It
		// would miss an etcd that starts late, so each round has a new one.
		cli, err := k.dialEtcd(p.node.cluster, p.node.share)
		if err != nil {
			return err
		}
		defer cli.Close()
		// The list needs a quorum, so an answer also shows that etcd accepts writes.
		list, err := cli.MemberList(rctx)
		if err != nil {
			return fmt.Errorf("etcd does not answer: %w", err)
		}
		own := func(m *etcdserverpb.Member) bool { return m.ID == p.self.ID && !m.IsLearner }
		if list.Header.ClusterId != p.clusterID || !slices.ContainsFunc(list.Members, own) || !want(list.Members) {
			return poll.Permanent{Err: fmt.Errorf("etcd %016x has the members %v, want only %s in etcd %016x", list.Header.ClusterId, list.Members, p.self, p.clusterID)}
		}
		return nil
	})
}

// recoveryStepLocked returns what a running recovery is doing, or "" when none runs. Stopping an etcd
// that a recovery left with --force-new-cluster counts as one, but not after a failed preparation: the
// control plane's loop then waits for the next one, which may need a delivery. The caller holds k.mu.
func (k *side) recoveryStepLocked() string {
	if k.recovering != nil && k.recovering.running() {
		return k.recovering.step
	}
	forced, err := k.state.ForcedEtcd()
	if err != nil {
		log.Printf("kubernetes: look for a forced etcd: %v", err)
	}
	if !forced {
		return ""
	}
	if failure, err := k.state.PreparationError(); err != nil || failure != "" {
		return ""
	}
	return "starting etcd without --" + knode.ForceNewClusterFlag + " after an interrupted recovery"
}
