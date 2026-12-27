package hooks

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"syscall"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

// Timeouts of the rollout hooks. The request to the agent ends a little earlier, see askWithin.
//   - etcdStateTimeout: two requests to etcd, for the members, health and leader, and then for the
//     cluster's ID.
//   - apiTimeout: one round of requests to the API server, or to etcd to hand off the leadership.
//   - drainTimeout: the longest time a drain waits for pods, plus a minute for the cordon and the
//     evictions.
//
// node-ready and components-current read the node's status and use statusTimeout. For the add-ons,
// components-current also asks the API server, within apiTimeout.
const (
	etcdStateTimeout = 2*agent.DefaultEtcdTimeout + 15*time.Second
	apiTimeout       = agent.DefaultEtcdTimeout + 15*time.Second
	drainTimeout     = agent.MaxDrainTimeout + time.Minute
)

// plan splits a change of the cluster into stages if it changes the API server.
func (h *Hooks) plan(_ context.Context, _ hook.Call, a rollout.PlanArgs) hook.Result[rollout.PlanFacts] {
	return rollout.Plan(a)
}

// etcdQuorum answers whether etcd keeps its quorum while the node in a reboots or restarts its API
// server.
func (h *Hooks) etcdQuorum(ctx context.Context, _ hook.Call, a rollout.QuorumArgs) hook.Result[hook.None] {
	var st agent.EtcdState
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodGet, "/etcd/state", nil, &st); err != nil {
		return failed[hook.None](err)
	}
	return rollout.Quorum(st.Members, st.ReservationError, a)
}

// etcdHealth returns etcd's voters and learners with their health, the leader and the cluster's ID.
// The descriptor's health check reads them as facts.etcd. If the node's own member does not answer,
// it returns only that member, as unhealthy, so that a phase that expects this node's etcd to be
// down can recognise it.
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

// apiServers returns the state of each control plane's API server and each Node's readiness. The
// descriptor's health check reads them as facts.apiServers and facts.nodes. If the node's own API
// server does not answer, it returns only that one, as not ready.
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

// drain cordons a Node and evicts its pods before a reboot.
func (h *Hooks) drain(ctx context.Context, _ hook.Call, a rollout.DrainArgs) hook.Result[rollout.Drained] {
	var d rollout.Drained
	if err := askWithin(ctx, drainTimeout, h.o.Socket, http.MethodPost, "/drain", a, &d); err != nil {
		return failed[rollout.Drained](err)
	}
	return hook.OK(d, "%s", rollout.DrainMessage(d))
}

// uncordon makes a drained Node schedulable again.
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

// etcdMoveLeader moves etcd's leadership away from a member before its reboot.
func (h *Hooks) etcdMoveLeader(ctx context.Context, _ hook.Call, a rollout.MoveLeaderArgs) hook.Result[rollout.Moved] {
	var m rollout.Moved
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodPost, "/etcd/move-leader", a, &m); err != nil {
		return failed[rollout.Moved](err)
	}
	return hook.OK(m, "%s leads", m.Leader)
}

// etcdRestartReserve reserves the restart of a node's etcd member before the node is drained and
// rebooted, or before a delivery that may restart it. No renewal, reboot or delivery can then
// restart another member meanwhile.
func (h *Hooks) etcdRestartReserve(ctx context.Context, _ hook.Call, a agent.RestartArgs) hook.Result[agent.RestartReserved] {
	var res agent.RestartReserved
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodPost, "/etcd/restart/reserve", a, &res); err != nil {
		return failed[agent.RestartReserved](err)
	}
	return hook.OK(res, "%s", res.Message)
}

// etcdRestartRelease releases a node's restart reservation once its member is a healthy voter again
// after the reboot or the delivery, or if the reboot was called off.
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

// vipReleaseTimeout limits the release of the VIPs. The holder resigns from the election within
// seconds, or gives up on etcd and lets its lease expire. The agent has a shorter limit, so that
// the hook still gets its reason if the node may still hold the VIPs.
const vipReleaseTimeout = agent.VIPReleaseTimeout + 15*time.Second

// vipRelease makes the node leave the VIP election before its reboot. Another control plane then
// takes over the VIPs while this node's API server still answers.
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

// vipResumeTimeout limits vip-resume. It is short because chalkos-k8s vip answers at once, without
// asking etcd.
const vipResumeTimeout = 15 * time.Second

// vipResume makes the node take part in the VIP election again, after vip-release was called for a
// reboot that was then called off. After a reboot there is nothing to end, because chalkos-k8s vip
// started anew. The hook always answers OK, because the stand-down also ends by itself, and an
// error would hold up the run and keep the node held.
func (h *Hooks) vipResume(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[rollout.VIPResumed] {
	var res rollout.VIPResumed
	err := askWithin(ctx, vipResumeTimeout, h.o.VIPSocket, http.MethodPost, "/vip/resume", nil, &res)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return hook.OK(res, "chalkos-k8s vip does not run, so the node does not stand down")
	case err != nil:
		return hook.OK(res, "could not end the stand-down: %v; it ends by itself within %v", err, agent.VIPStandDown)
	case !res.Resumed:
		return hook.OK(res, "it did not stand down")
	}
	return hook.OK(res, "takes part in the VIP election again")
}

// NodeReadyArgs are the arguments of node-ready. DaemonSets are the ones, as namespace/name, whose
// pod on the node must be Ready and running in this boot too.
type NodeReadyArgs struct {
	DaemonSets []string `json:"daemonSets,omitempty"`
}

// nodeReady checks that the node's Node and its pods of the given DaemonSets are Ready. The agent
// does not count a status from before the node's boot.
func (h *Hooks) nodeReady(ctx context.Context, _ hook.Call, a NodeReadyArgs) hook.Result[hook.None] {
	var s agent.StatusAnswer
	if err := askWithin(ctx, statusTimeout, h.o.Socket, http.MethodGet, "/status", nil, &s); err != nil {
		return hook.Retry[hook.None](agentRetry, "the agent does not answer: %v", err)
	}
	if s.NodeReady != "True" {
		return hook.Retry[hook.None](agentRetry, "its Node is not Ready: %s", cmp.Or(s.NodeReady, "unknown"))
	}
	if len(a.DaemonSets) > 0 && s.PodsError != "" {
		return hook.Retry[hook.None](agentRetry, "its pods are unknown: %s", s.PodsError)
	}
	for _, ds := range a.DaemonSets {
		if !slices.Contains(s.ReadyDaemonSets, ds) {
			return hook.Retry[hook.None](agentRetry, "the node has no Ready pod of the DaemonSet %s that started since its boot", ds)
		}
	}
	return hook.OK(hook.None{}, "its Node is Ready")
}

// ComponentsArgs are the arguments of components-current. Files also asks whether a control plane's
// static pods run on the node's current files. Addons also asks whether every workload of the
// cluster's add-ons was restarted with the current Kubernetes CAs, and whether none of their pods
// from before the restart runs. It does not ask for the pods of workloads that replace them only
// when they are deleted.
type ComponentsArgs struct {
	Files  bool `json:"files,omitempty"`
	Addons bool `json:"addons,omitempty"`
}

// componentsCurrent checks that the node's Node is Ready and that its control plane runs what its
// config names.
func (h *Hooks) componentsCurrent(ctx context.Context, _ hook.Call, args ComponentsArgs) hook.Result[hook.None] {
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
	if args.Files && s.Kind == kubernetes.KindControlPlane {
		err := rollout.ControlPlaneOnFiles(rollout.OnFiles{Phase: s.Phase, State: s.State, ControlPlane: s.ControlPlane, ControlPlaneCurrent: s.ControlPlaneCurrent})
		if err != nil {
			return hook.Retry[hook.None](agentRetry, "%v", err)
		}
	}
	if !args.Addons {
		return hook.OK(hook.None{}, "its components are current")
	}
	var left []string
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodGet, "/addons-to-restart", nil, &left); err != nil {
		return hook.Retry[hook.None](agentRetry, "list the add-ons that still have to restart: %v", err)
	}
	if len(left) > 0 {
		return hook.Retry[hook.None](agentRetry, "the add-ons' restart with the current Kubernetes CAs is not over: %s", listed(left))
	}
	return hook.OK(hook.None{}, "its components are current, and the add-ons restarted with the current CAs")
}
