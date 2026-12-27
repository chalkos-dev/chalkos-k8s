// The comments // --8<-- mark the section the docs include.

package hooks

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Timeouts of the etcd hooks. The request to the agent ends a little earlier, see askWithin.
//   - etcdMembersTimeout: one request to etcd for the members, health and leader, or to read or
//     delete etcd's restart reservation.
//   - removeTimeout: two requests to etcd, for the members and the removal.
//   - leaveTimeout: a whole leave: removing the node's member and stopping its control plane and
//     etcd.
//   - recoverTimeout: one wait for a recovery of etcd. The recovery itself goes on in the agent, and
//     the next call waits for it again.
const (
	etcdMembersTimeout = agent.DefaultEtcdTimeout + 15*time.Second
	removeTimeout      = 2*agent.DefaultEtcdTimeout + 15*time.Second
	leaveTimeout       = 5 * time.Minute
	recoverTimeout     = agent.DefaultRecoverWait + 30*time.Second
)

// EtcdMembers is the answer of etcd-members: the members of the node's etcd cluster.
type EtcdMembers struct {
	Members []EtcdMemberRow `json:"members"`
}

// EtcdMemberRow is one member in the answer of etcd-members.
type EtcdMemberRow struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Voter   bool   `json:"voter"`
	Leader  bool   `json:"leader"`
	Healthy bool   `json:"healthy"`
	Problem string `json:"problem"`
}

// LeaveArgs are the arguments of etcd-leave: whether to remove the node's member through the other
// members even if it does not answer itself, and the member that takes over the leadership.
type LeaveArgs struct {
	ThroughOthers bool   `json:"throughOthers"`
	Leader        string `json:"leader"`
}

// RemoveMemberArgs are the arguments of etcd-remove-member: the member by name or ID, whether to
// remove it even if the remaining voters would not keep a healthy quorum, and the member that takes
// over the leadership.
type RemoveMemberArgs struct {
	Member       string `json:"member"`
	IgnoreQuorum bool   `json:"ignoreQuorum"`
	Leader       string `json:"leader"`
}

// RecoverArgs are the arguments of etcd-recover: all other members of etcd, by name or ID, which
// the operator declares lost for good.
type RecoverArgs struct {
	Lost []string `json:"lost"`
}

// --8<-- [start:etcd-members]

// etcdMembers lists the members of the node's etcd cluster, as seen by the node's own member.
func (h *Hooks) etcdMembers(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[EtcdMembers] {
	var list []agent.EtcdMember
	if err := askWithin(ctx, etcdMembersTimeout, h.o.Socket, http.MethodGet, "/etcd/members", nil, &list); err != nil {
		return failed[EtcdMembers](err)
	}
	rows := EtcdMembers{Members: []EtcdMemberRow{}}
	for _, m := range list {
		rows.Members = append(rows.Members, EtcdMemberRow{Name: m.Name, ID: m.ID, Voter: !m.Learner, Leader: m.Leader, Healthy: m.Unhealthy == "", Problem: m.Unhealthy})
	}
	return hook.OK(rows, "members: %d", len(rows.Members))
}

// --8<-- [end:etcd-members]

// etcdLeave takes the node out of etcd.
func (h *Hooks) etcdLeave(ctx context.Context, c hook.Call, a LeaveArgs) hook.Result[hook.None] {
	req := agent.LeaveRequest{ThroughOthers: a.ThroughOthers, Leader: a.Leader}
	if err := askWithin(ctx, leaveTimeout, h.o.Socket, http.MethodPost, "/etcd/leave", req, &struct{}{}); err != nil {
		return failed[hook.None](err)
	}
	return hook.OK(hook.None{}, "%s left etcd; reinstall it to join the cluster again", c.Self)
}

// etcdRemoveMember removes another member from the node's etcd cluster.
func (h *Hooks) etcdRemoveMember(ctx context.Context, _ hook.Call, a RemoveMemberArgs) hook.Result[hook.None] {
	req := agent.RemoveMemberRequest{Member: a.Member, IgnoreQuorum: a.IgnoreQuorum, Leader: a.Leader}
	var m agent.EtcdMember
	if err := askWithin(ctx, removeTimeout, h.o.Socket, http.MethodPost, "/etcd/remove-member", req, &m); err != nil {
		return failed[hook.None](err)
	}
	return hook.OK(hook.None{}, "removed the etcd member %s (%s)", m.Name, m.ID)
}

// etcdRecover makes the node etcd's only member after the others were lost.
func (h *Hooks) etcdRecover(ctx context.Context, _ hook.Call, a RecoverArgs) hook.Result[agent.RecoverAnswer] {
	var r agent.RecoverAnswer
	if err := askWithin(ctx, recoverTimeout, h.o.Socket, http.MethodPost, "/etcd/recover", agent.RecoverRequest(a), &r); err != nil {
		return failed[agent.RecoverAnswer](err)
	}
	removed := make([]string, len(r.Removed))
	for i, m := range r.Removed {
		removed[i] = cmp.Or(m.Name, m.ID)
	}
	return hook.OK(r, "etcd %s runs on %s alone; removed %s; reinstall their machines before they join again, and never start their old disks", r.ClusterID, r.Member.Name, strs.And(removed))
}

// etcdRestartLock shows etcd's restart reservation: its holder, since when, and for how long at
// most.
func (h *Hooks) etcdRestartLock(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[agent.RestartLock] {
	var l agent.RestartLock
	if err := askWithin(ctx, etcdMembersTimeout, h.o.Socket, http.MethodGet, "/etcd/restart", nil, &l); err != nil {
		return failed[agent.RestartLock](err)
	}
	if l.Holder == "" {
		return hook.OK(l, "no one holds etcd's restart reservation")
	}
	return hook.OK(l, "%s holds etcd's restart reservation since %s, for %s more at most (lease %s of %s)", l.Holder, l.Since.Format(time.RFC3339), l.TTL, l.LeaseID, l.Lease)
}

// etcdRestartUnlock deletes etcd's restart reservation if the holder in a still has it. It is for a
// holder that was lost.
func (h *Hooks) etcdRestartUnlock(ctx context.Context, _ hook.Call, a agent.RestartUnlockArgs) hook.Result[agent.RestartUnlocked] {
	var u agent.RestartUnlocked
	if err := askWithin(ctx, etcdMembersTimeout, h.o.Socket, http.MethodPost, "/etcd/restart/unlock", a, &u); err != nil {
		return failed[agent.RestartUnlocked](err)
	}
	if !u.Deleted {
		return hook.OK(u, "no one holds etcd's restart reservation")
	}
	return hook.OK(u, "deleted etcd's restart reservation of %s", u.Holder)
}

// --8<-- [start:failed]

// failed turns an error of the agent into an answer: DENIED with its reason if the agent refused,
// and RETRY otherwise, for example when the agent or etcd does not answer.
func failed[F any](err error) hook.Result[F] {
	if r, ok := errors.AsType[*agent.Refusal](err); ok {
		return hook.Denied[F](r.Reason, "%s", r.Message)
	}
	return hook.Retry[F](agentRetry, "%v", err)
}

// --8<-- [end:failed]

// agentMargin is the time a hook keeps after its request to the agent ends, so that it can still
// answer before chalkd's deadline.
const agentMargin = 5 * time.Second

// askWithin is agent.Ask with a deadline agentMargin before the end of the hook's timeout.
func askWithin(ctx context.Context, budget time.Duration, socket, method, endpoint string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, budget-agentMargin)
	defer cancel()
	return agent.Ask(ctx, socket, method, endpoint, in, out)
}
