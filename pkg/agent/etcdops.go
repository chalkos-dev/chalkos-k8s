package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

// Reasons of the agent's refusals. The hooks answer them as DENIED.
const (
	// ReasonNotControlPlane: the node is a worker, which runs no etcd member.
	ReasonNotControlPlane = "NOT_CONTROL_PLANE"
	// ReasonNotEtcdMember: the node is no etcd member, or not one yet.
	ReasonNotEtcdMember = "NOT_ETCD_MEMBER"
	// ReasonLeftEtcd: the node left etcd already.
	ReasonLeftEtcd = "LEFT_ETCD"
	// ReasonUnknownMember: etcd has no member with that name or ID.
	ReasonUnknownMember = "UNKNOWN_MEMBER"
	// ReasonOwnMember: the member to remove is the node's own, which only a leave can remove.
	ReasonOwnMember = "OWN_MEMBER"
	// ReasonQuorum: the remaining voters would have no healthy quorum.
	ReasonQuorum = "QUORUM"
	// ReasonEtcdSplit: the members the node reaches belong to more than one etcd cluster.
	ReasonEtcdSplit = "ETCD_SPLIT"
	// ReasonMemberSilent: the node's own member does not answer, and the request did not allow
	// leaving through the other members.
	ReasonMemberSilent = "MEMBER_SILENT"
	// ReasonRefused: etcd refused the change.
	ReasonRefused = "REFUSED"
	// ReasonLearner: the node's own member is a learner, from which etcd cannot be recovered.
	ReasonLearner = "LEARNER"
	// ReasonMemberAnswers: another member, or an API server that has a quorum, still answers.
	ReasonMemberAnswers = "MEMBER_ANSWERS"
	// ReasonLostMembers: the members given as lost are not exactly etcd's other members.
	ReasonLostMembers = "LOST_MEMBERS"
	// ReasonRecoveryFailed: a recovery of etcd did not succeed. The message says whether etcd may
	// already have removed the lost members. The recovery can be tried again.
	ReasonRecoveryFailed = "RECOVERY_FAILED"
	// ReasonOtherHolder: the holder given to an unlock does not hold etcd's restart reservation.
	ReasonOtherHolder = "OTHER_HOLDER"
	// ReasonNoNode: the cluster has no Node with that name, or the name is invalid.
	ReasonNoNode = "NO_NODE"
	// ReasonEmptyDirVolumes: a drain would delete the data in pods' emptyDir volumes.
	ReasonEmptyDirVolumes = rollout.EmptyDirVolumes
	// ReasonDrainFailed: the pods of a drain did not stop, or their evictions were refused.
	ReasonDrainFailed = rollout.DrainFailed
)

// Reasons lists the reasons of the agent's refusals.
var Reasons = []string{
	ReasonNotControlPlane, ReasonNotEtcdMember, ReasonLeftEtcd, ReasonUnknownMember, ReasonOwnMember,
	ReasonQuorum, ReasonEtcdSplit, ReasonMemberSilent, ReasonRefused, ReasonNoNode, ReasonEmptyDirVolumes,
	ReasonDrainFailed, ReasonRevokedListFull, ReasonOtherHolder, ReasonLearner, ReasonMemberAnswers,
	ReasonLostMembers, ReasonRecoveryFailed,
}

// Refusal is an error that a retry does not change. The hooks answer it as DENIED with its Reason.
// Other errors, for example when etcd does not answer, may be temporary.
type Refusal struct {
	Reason  string `json:"reason"`
	Message string `json:"error"`
}

func (r *Refusal) Error() string { return r.Message }

// refuse returns a Refusal with the reason.
func refuse(reason, format string, args ...any) *Refusal {
	return &Refusal{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// EtcdMember is a member of the node's etcd cluster. ID is in hex. Unhealthy says why the member is
// unhealthy and is empty for a healthy one.
type EtcdMember struct {
	Name      string   `json:"name"`
	ID        string   `json:"id"`
	PeerURLs  []string `json:"peerURLs"`
	Learner   bool     `json:"learner"`
	Leader    bool     `json:"leader"`
	Unhealthy string   `json:"unhealthy,omitempty"`
}

func memberOf(m etcd.Member, unhealthy error, leader uint64) EtcdMember {
	e := EtcdMember{Name: m.Name, ID: fmt.Sprintf("%x", m.ID), PeerURLs: m.PeerURLs, Learner: m.Learner, Leader: m.ID == leader}
	if e.PeerURLs == nil {
		e.PeerURLs = []string{}
	}
	if unhealthy != nil {
		e.Unhealthy = unhealthy.Error()
	}
	return e
}

// EtcdMembers lists the members of the node's etcd cluster as the node's own member sees them, with
// their health and the leader. The node must be an etcd member.
func (a *Agent) EtcdMembers(ctx context.Context) ([]EtcdMember, error) {
	k := a.k
	cp, err := k.etcdMember()
	if err != nil {
		return nil, err
	}
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	members, err := cli.Members(ctx)
	if err != nil {
		return nil, err
	}
	unhealthy := cli.Health(ctx, members)
	var leader uint64
	if l, err := cli.Leader(ctx, members, unhealthy); err == nil {
		leader = l.ID
	}
	list := []EtcdMember{}
	for _, m := range members {
		list = append(list, memberOf(m, unhealthy[m.ID], leader))
	}
	slices.SortFunc(list, func(a, b EtcdMember) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// EtcdRemoveMember removes the member with the given name or ID from the node's etcd cluster, for
// example for a control plane that is gone. ignoreQuorum removes it even when the remaining voters
// would have no healthy quorum. leader is the name of the member that takes over the leadership if
// the removed one leads. It refuses to remove the node's own member; use EtcdLeave for that.
func (a *Agent) EtcdRemoveMember(ctx context.Context, member string, ignoreQuorum bool, leader string) (EtcdMember, error) {
	k := a.k
	cp, err := k.etcdMember()
	if err != nil {
		return EtcdMember{}, err
	}
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return EtcdMember{}, err
	}
	defer cli.Close()
	rctx, cancel := k.etcdRequest(ctx)
	members, err := cli.Members(rctx)
	cancel()
	if err != nil {
		return EtcdMember{}, err
	}
	m, err := etcd.Find(members, member)
	if err != nil {
		return EtcdMember{}, refuse(ReasonUnknownMember, "%v", err)
	}
	if self, ok, err := k.ownMember(members, cp.name); err != nil {
		return EtcdMember{}, err
	} else if ok && self.ID == m.ID {
		return EtcdMember{}, refuse(ReasonOwnMember, "%s is this node's own member; chalkctl k8s etcd-leave --node %s takes the node out of etcd", cp.name, cp.name)
	}
	rctx, cancel = k.etcdRequest(ctx)
	err = cli.Remove(rctx, m.ID, ignoreQuorum, leader)
	cancel()
	if _, ok := errors.AsType[*etcd.QuorumError](err); ok {
		return EtcdMember{}, refuse(ReasonQuorum, "%v; pass --ignore-quorum to remove it anyway", err)
	}
	if err != nil {
		return EtcdMember{}, removeError(err)
	}
	log.Printf("kubernetes: removed the etcd member %s", m)
	return memberOf(m, nil, 0), nil
}

// removeError classifies a failed removal of a member. When etcd did not answer in time, a retry
// may succeed, so the error is returned as it is. When etcd refused, it becomes a Refusal.
func removeError(err error) error {
	code := status.Code(err)
	if e, ok := errors.AsType[rpctypes.EtcdError](err); ok {
		code = e.Code()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		code == codes.Unavailable || code == codes.DeadlineExceeded {
		return err
	}
	return refuse(ReasonRefused, "%v", err)
}

// EtcdLeave takes the node out of etcd. It removes the node's member through the other members,
// provided that the remaining voters keep a healthy quorum. It then stops the node's control plane
// and etcd and deletes what the membership left behind.
//
// throughOthers allows this even when the node's own member does not answer. leader is the name of
// the member that takes over etcd's leadership. If the node's member is already removed and the
// node is marked as left, only the local steps are finished.
func (a *Agent) EtcdLeave(ctx context.Context, throughOthers bool, leader string) error {
	k := a.k
	cp, err := k.controlPlane()
	if err != nil {
		return err
	}
	m, leftovers, err := k.state.ReadMembership()
	switch {
	case err != nil:
		return err
	case m == knode.MembershipLeft && holdsMembership(leftovers):
		// etcd already removed the member. Only local steps remain, so the cluster need not answer.
		k.membership.Lock()
		defer k.membership.Unlock()
		return k.finishLeave(ctx, cp.cluster, cp.name)
	case m == knode.MembershipLeft:
		return refuse(ReasonLeftEtcd, "the node left etcd already; reinstall it to join the cluster again")
	case mayBeMember(m, leftovers):
		return k.leaveEtcd(ctx, cp, m == knode.MembershipBootstrapped, throughOthers, leader)
	}
	return refuse(ReasonNotEtcdMember, "the node is not an etcd member")
}
