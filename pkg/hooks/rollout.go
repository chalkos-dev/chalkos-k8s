package hooks

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

// The budgets of the rollout's hooks that ask the agent, each the hook's timeout, which its
// request to the agent ends before (askWithin):
//   - etcdStateTimeout: etcd's members, health and leader, then the cluster's ID, two requests
//     to etcd;
//   - apiTimeout: one round of requests to the API server, or to etcd for a hand-off of its
//     leadership;
//   - drainTimeout: the longest wait for pods a drain takes, and a minute for its cordon and
//     evictions.
//
// node-ready and components-current read the node's status, within statusTimeout.
const (
	etcdStateTimeout = 2*agent.DefaultEtcdTimeout + 15*time.Second
	apiTimeout       = agent.DefaultEtcdTimeout + 15*time.Second
	drainTimeout     = agent.MaxDrainTimeout + time.Minute
)

// plan splits a change of the cluster into stages when it changes the API server.
func (h *Hooks) plan(_ context.Context, _ hook.Call, a rollout.PlanArgs) hook.Result[rollout.PlanFacts] {
	return rollout.Plan(a)
}

// etcdQuorum says whether etcd keeps its quorum while the node the arguments name reboots or
// restarts its API server.
func (h *Hooks) etcdQuorum(ctx context.Context, _ hook.Call, a rollout.QuorumArgs) hook.Result[hook.None] {
	var st agent.EtcdState
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodGet, "/etcd/state", nil, &st); err != nil {
		return failed[hook.None](err)
	}
	return rollout.Quorum(st.Members, st.ReservationError, a)
}

// etcdHealth answers etcd's voters and learners with their health, the leader and the cluster's
// ID, which cluster health's expect reads as facts.etcd. While the node's own member does not
// answer, it answers that member alone, unhealthy, so a phase that expects this node's etcd down
// matches it.
func (h *Hooks) etcdHealth(ctx context.Context, c hook.Call, _ hook.None) hook.Result[rollout.EtcdHealth] {
	var st agent.EtcdState
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodGet, "/etcd/state", nil, &st); err != nil {
		if _, refused := errors.AsType[*agent.Refusal](err); refused {
			return failed[rollout.EtcdHealth](err)
		}
		return hook.OK(rollout.NewEtcdHealth([]rollout.Member{{Name: c.Self, Unhealthy: err.Error()}}, ""), "this node's etcd member does not answer: %v", err)
	}
	f := rollout.NewEtcdHealth(st.Members, st.ClusterID)
	healthy := 0
	for _, v := range f.Etcd.Voters {
		if v.Healthy {
			healthy++
		}
	}
	return hook.OK(f, "%d of %s healthy, leader %s", healthy, strs.Count(len(f.Etcd.Voters), "voter"), cmp.Or(f.Etcd.Leader, "none"))
}

// apiServers answers each control plane's API server and each Node's readiness, which cluster
// health's expect reads as facts.apiServers and facts.nodes. While the node's own API server does
// not answer, it answers that one alone, not ready.
func (h *Hooks) apiServers(ctx context.Context, c hook.Call, _ hook.None) hook.Result[rollout.APIServers] {
	var f rollout.APIServers
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodGet, "/api-servers", nil, &f); err != nil {
		if _, refused := errors.AsType[*agent.Refusal](err); refused {
			return failed[rollout.APIServers](err)
		}
		return hook.OK(rollout.APIServers{APIServers: []rollout.APIServer{{Node: c.Self}}, Nodes: []rollout.NodeReady{}}, "this node's API server does not answer: %v", err)
	}
	servers, ready := 0, 0
	for _, a := range f.APIServers {
		if a.Ready {
			servers++
		}
	}
	for _, n := range f.Nodes {
		if n.Ready {
			ready++
		}
	}
	return hook.OK(f, "API servers %d/%d; Nodes %d/%d", servers, len(f.APIServers), ready, len(f.Nodes))
}

// drain cordons a Node and evicts its pods, as before its reboot.
func (h *Hooks) drain(ctx context.Context, _ hook.Call, a rollout.DrainArgs) hook.Result[rollout.Drained] {
	var d rollout.Drained
	if err := askWithin(ctx, drainTimeout, h.o.Socket, http.MethodPost, "/drain", a, &d); err != nil {
		return failed[rollout.Drained](err)
	}
	return hook.OK(d, "%s", rollout.DrainMessage(d))
}

// uncordon makes a Node a drain cordoned schedulable again.
func (h *Hooks) uncordon(ctx context.Context, _ hook.Call, a rollout.NodeArgs) hook.Result[rollout.Uncordoned] {
	var u rollout.Uncordoned
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodPost, "/uncordon", a, &u); err != nil {
		return failed[rollout.Uncordoned](err)
	}
	if !u.Uncordoned {
		return hook.OK(u, "%s was not cordoned by a drain", a.Node)
	}
	return hook.OK(u, "uncordoned")
}

// etcdMoveLeader moves etcd's leadership away from a member, as before its reboot.
func (h *Hooks) etcdMoveLeader(ctx context.Context, _ hook.Call, a rollout.MoveLeaderArgs) hook.Result[rollout.Moved] {
	var m rollout.Moved
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodPost, "/etcd/move-leader", a, &m); err != nil {
		return failed[rollout.Moved](err)
	}
	return hook.OK(m, "%s leads", m.Leader)
}

// etcdRestartReserve reserves the restart of etcd's member of the node about to reboot, before
// its drain, so no renewal or other reboot restarts another member meanwhile.
func (h *Hooks) etcdRestartReserve(ctx context.Context, _ hook.Call, a agent.RestartArgs) hook.Result[agent.RestartReserved] {
	var res agent.RestartReserved
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodPost, "/etcd/restart/reserve", a, &res); err != nil {
		return failed[agent.RestartReserved](err)
	}
	return hook.OK(res, "%s", res.Message)
}

// etcdRestartRelease releases etcd's restart reservation of a node that rebooted once its member
// is a healthy voter again, or whose reboot was called off.
func (h *Hooks) etcdRestartRelease(ctx context.Context, _ hook.Call, a agent.RestartArgs) hook.Result[agent.RestartReleased] {
	var rel agent.RestartReleased
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodPost, "/etcd/restart/release", a, &rel); err != nil {
		return failed[agent.RestartReleased](err)
	}
	if !rel.Released {
		return hook.OK(rel, "%s held no restart reservation", a.Node)
	}
	return hook.OK(rel, "%s released etcd's restart reservation", a.Node)
}

// vipReleaseTimeout bounds a release of the VIPs: the holder resigns from the election within
// seconds, or gives up on etcd and lets its lease expire. The agent answers within its own bound,
// so the hook hears why a node may still hold them.
const vipReleaseTimeout = agent.VIPReleaseTimeout + 15*time.Second

// vipRelease makes the node stand down from the VIP election, as before its reboot, so another
// control plane takes the VIPs over while the node's API server still answers.
func (h *Hooks) vipRelease(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[rollout.VIPReleased] {
	var rel rollout.VIPReleased
	if err := askWithin(ctx, vipReleaseTimeout, h.o.VIPSocket, http.MethodPost, "/vip/release", nil, &rel); err != nil {
		return failed[rollout.VIPReleased](err)
	}
	if !rel.Released {
		return hook.OK(rel, "it held no VIPs")
	}
	return hook.OK(rel, "released the VIPs")
}

// nodeReady checks that the node's Node is Ready.
func (h *Hooks) nodeReady(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[hook.None] {
	var s agent.StatusAnswer
	if err := askWithin(ctx, statusTimeout, h.o.Socket, http.MethodGet, "/status", nil, &s); err != nil {
		return hook.Retry[hook.None](agentRetry, "the agent does not answer: %v", err)
	}
	if s.NodeReady != "True" {
		return hook.Retry[hook.None](agentRetry, "its Node is not Ready: %s", cmp.Or(s.NodeReady, "unknown"))
	}
	return hook.OK(hook.None{}, "its Node is Ready")
}

// componentsCurrent checks that the node's Node is Ready and its control plane runs what its
// config names.
func (h *Hooks) componentsCurrent(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[hook.None] {
	var s agent.StatusAnswer
	if err := askWithin(ctx, statusTimeout, h.o.Socket, http.MethodGet, "/status", nil, &s); err != nil {
		return hook.Retry[hook.None](agentRetry, "the agent does not answer: %v", err)
	}
	err := rollout.ComponentsCurrent(rollout.Components{
		Kind: s.Kind, Phase: s.Phase, NodeReady: s.NodeReady, NodeReadyReason: s.NodeReadyReason, NodeReadyMessage: s.NodeReadyMessage,
		ControlPlanePods: s.ControlPlanePods, ControlPlanePodsCurrent: s.ControlPlanePodsCurrent,
	})
	if err != nil {
		return hook.Retry[hook.None](agentRetry, "%v", err)
	}
	return hook.OK(hook.None{}, "its components are current")
}
