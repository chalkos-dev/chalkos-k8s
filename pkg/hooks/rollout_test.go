package hooks

import (
	"net"
	"path/filepath"
	"testing"

	hookv1 "github.com/chalkos-dev/chalkos/pkg/api/hook/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

// TestRolloutHooks proves that the rollout's hooks turn the agent's answers into theirs: etcd's
// quorum and health, the API servers, a drain, an uncordon, a move of the leadership, the Node's
// readiness and the components.
func TestRolloutHooks(t *testing.T) {
	state := agent.EtcdState{ClusterID: "8f3a1c62d0e94b17", Members: []rollout.Member{
		{ID: "a", Name: "cp1", Leader: true}, {ID: "b", Name: "cp2"}, {ID: "c", Name: "cp3", Unhealthy: "no answer"},
	}}
	var drained, uncordoned, reserved, released map[string]any
	socket := serveAgent(t, map[string]any{
		"GET /etcd/state":  state,
		"GET /api-servers": rollout.APIServers{APIServers: []rollout.APIServer{{Node: "cp1", Ready: true}}, Nodes: []rollout.NodeReady{{Name: "cp1", Ready: true}, {Name: "w1"}}},
		"GET /status":      map[string]any{"kind": "worker", "phase": "joined", "nodeReady": "False", "nodeReadyMessage": "PLEG is not healthy"},
		"POST /drain": func(body map[string]any) any {
			drained = body
			return rollout.Drained{Marked: true, Evicted: []string{"default/web-1"}, Kept: []string{}, Unmanaged: []string{}}
		},
		"POST /uncordon": func(body map[string]any) any {
			uncordoned = body
			return rollout.Uncordoned{Uncordoned: true}
		},
		"POST /etcd/move-leader": rollout.Moved{Leader: "cp2"},
		"POST /etcd/restart/reserve": func(body map[string]any) any {
			reserved = body
			return agent.RestartReserved{Reserved: true, TTL: "30m0s", Message: "cp1 holds etcd's restart reservation for 30m0s at most"}
		},
		"POST /etcd/restart/release": func(body map[string]any) any {
			released = body
			return agent.RestartReleased{Released: true}
		},
	})
	// Without cp1, only cp2 of the three voters is healthy, but the quorum needs two.
	if r := runWith(t, socket, "etcd-quorum", map[string]any{"node": "cp1", "reboot": true}); r.GetResult() != hookv1.RunResponse_RESULT_RETRY {
		t.Errorf("etcd-quorum: %v", r)
	}
	r := run(t, socket, "etcd-health")
	if !ok(r) || r.GetMessage() != "2 of 3 voters healthy, leader cp1" {
		t.Errorf("etcd-health: %v", r)
	}
	if r := run(t, socket, "api-servers"); !ok(r) || r.GetMessage() != "API servers 1/1; Nodes 1/2" {
		t.Errorf("api-servers: %v", r)
	}
	r = runWith(t, socket, "drain", map[string]any{"node": "w1", "deleteEmptyDir": true})
	if !ok(r) || r.GetMessage() != "cordoned, evicted 1 pod, kept 0" || drained["node"] != "w1" || drained["deleteEmptyDir"] != true {
		t.Errorf("drain: %v, asked %v", r, drained)
	}
	if r := runWith(t, socket, "uncordon", map[string]any{"node": "w1"}); !ok(r) || r.GetMessage() != "uncordoned" || uncordoned["node"] != "w1" {
		t.Errorf("uncordon: %v, asked %v", r, uncordoned)
	}
	if r := runWith(t, socket, "etcd-move-leader", map[string]any{"away": "cp1", "leader": ""}); !ok(r) || r.GetMessage() != "cp2 leads" {
		t.Errorf("etcd-move-leader: %v", r)
	}
	if r := runWith(t, socket, "etcd-restart-reserve", map[string]any{"node": "cp1"}); !ok(r) || r.GetMessage() != "cp1 holds etcd's restart reservation for 30m0s at most" || reserved["node"] != "cp1" {
		t.Errorf("etcd-restart-reserve: %v, asked %v", r, reserved)
	}
	if r := runWith(t, socket, "etcd-restart-release", map[string]any{"node": "cp1"}); !ok(r) || r.GetMessage() != "cp1 released etcd's restart reservation" || released["node"] != "cp1" {
		t.Errorf("etcd-restart-release: %v, asked %v", r, released)
	}
	if r := run(t, socket, "node-ready"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "its Node is not Ready: False" {
		t.Errorf("node-ready: %v", r)
	}
	if r := run(t, socket, "components-current"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "its Node is not Ready: False: PLEG is not healthy" {
		t.Errorf("components-current: %v", r)
	}

	network := serveAgent(t, map[string]any{"GET /status": map[string]any{"nodeReady": "True", "readyDaemonSets": []string{"kube-system/cilium"}}})
	if r := runWith(t, network, "node-ready", map[string]any{"daemonSets": []any{"kube-system/cilium"}}); !ok(r) {
		t.Errorf("node-ready with the network's pod Ready: %v", r)
	}
	if r := runWith(t, network, "node-ready", map[string]any{"daemonSets": []any{"kube-system/cilium", "kube-system/cilium-envoy"}}); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "the node has no Ready pod of the DaemonSet kube-system/cilium-envoy that started since its boot" {
		t.Errorf("node-ready without the network's pod: %v", r)
	}
	noPods := serveAgent(t, map[string]any{"GET /status": map[string]any{"nodeReady": "True", "podsError": "pods is forbidden"}})
	if r := runWith(t, noPods, "node-ready", map[string]any{"daemonSets": []any{"kube-system/cilium"}}); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "its pods are unknown: pods is forbidden" {
		t.Errorf("node-ready without the node's pods: %v", r)
	}
	if r := run(t, noPods, "node-ready"); !ok(r) {
		t.Errorf("node-ready without DaemonSets and the node's pods: %v", r)
	}

	// The node's own etcd member and API server do not answer, so each hook reports only that one,
	// as unhealthy. A drain the agent refuses is DENIED.
	down := serveAgent(t, map[string]any{
		"POST /drain": &agent.Refusal{Reason: agent.ReasonDrainFailed, Message: "drain w1: pods default/guarded still run"},
	})
	r = run(t, down, "etcd-health")
	voters, _ := r.GetFacts().AsMap()["etcd"].(map[string]any)["voters"].([]any)
	if !ok(r) || len(voters) != 1 || voters[0].(map[string]any)["name"] != "cp1" || voters[0].(map[string]any)["healthy"] != false {
		t.Errorf("etcd-health without the node's member: %v", r)
	}
	r = run(t, down, "api-servers")
	servers, _ := r.GetFacts().AsMap()["apiServers"].([]any)
	if !ok(r) || len(servers) != 1 || servers[0].(map[string]any)["ready"] != false {
		t.Errorf("api-servers without the node's API server: %v", r)
	}
	if r := runWith(t, down, "drain", map[string]any{"node": "w1"}); !denied(r, agent.ReasonDrainFailed) {
		t.Errorf("drain refused: %v", r)
	}

	// The restart reservation cannot be read. The quorum gate waits, but etcd-health still reports
	// every member as its probe found it.
	unread := agent.EtcdState{ClusterID: "8f3a1c62d0e94b17", ReservationError: "etcdserver: request timed out", Members: []rollout.Member{
		{ID: "a", Name: "cp1", Leader: true}, {ID: "b", Name: "cp2"}, {ID: "c", Name: "cp3"},
	}}
	unknown := serveAgent(t, map[string]any{"GET /etcd/state": unread})
	if r := runWith(t, unknown, "etcd-quorum", map[string]any{"node": "cp1", "reboot": true}); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "cannot read etcd's restart reservation: etcdserver: request timed out" {
		t.Errorf("etcd-quorum with an unreadable reservation: %v", r)
	}
	if r := run(t, unknown, "etcd-health"); !ok(r) || r.GetMessage() != "3 of 3 voters healthy, leader cp1" {
		t.Errorf("etcd-health with an unreadable reservation: %v", r)
	}
}

// TestPlanHookArguments proves that the plan hook accepts the engine's arguments: the nodes with
// all their facts, their running and desired config and image, and the run's flags.
func TestPlanHookArguments(t *testing.T) {
	node := func(apiServer string) map[string]any {
		return map[string]any{
			"running": map[string]any{"config": map[string]any{"version": "4f1c", "documents": []any{}}, "image": map[string]any{"kubernetes": "1.37.3", "cni": "flannel"}},
			"desired": map[string]any{"config": map[string]any{"version": "", "documents": []any{map[string]any{
				"apiVersion": "k8s.chalkos.dev/v1alpha1", "kind": "Cluster", "name": "default",
				"spec": map[string]any{"images": map[string]any{"apiServer": "registry.k8s.io/kube-apiserver:" + apiServer}},
			}}}, "image": map[string]any{"kubernetes": "1.37.3", "cni": "flannel"}},
			"status": map[string]any{"kind": "controlplane", "phase": "bootstrapped", "nodeReady": "True", "addonsApplied": true, "controlPlaneCurrent": true,
				"versions": map[string]any{"apiServer": "1.37.3", "controllerManager": "1.37.3", "scheduler": "1.37.3", "kubelet": "1.37.3"},
				"vip":      map[string]any{"holder": false, "resume": true}, "etcd": map[string]any{"member": true, "voter": true, "learner": false, "leader": true, "healthy": true, "clusterId": "8f3a1c62d0e94b17"}},
		}
	}
	r := runWith(t, serveAgent(t, map[string]any{}), "plan", map[string]any{"nodes": map[string]any{"cp1": node("v1.38.0")},
		"flags": map[string]any{"allowDowngrade": false, "deleteEmptyDir": false}})
	stages, _ := r.GetFacts().AsMap()["stages"].([]any)
	if !ok(r) || len(stages) != 2 {
		t.Errorf("plan of a minor upgrade: %v", r)
	}
}

// TestVIPRelease proves that vip-release asks chalkos-k8s vip on its own socket and reports whether
// the node held the VIPs.
func TestVIPRelease(t *testing.T) {
	for _, tc := range []struct {
		held bool
		want string
	}{{true, "released the VIPs"}, {false, "it held no VIPs"}} {
		vip := serveAgent(t, map[string]any{"POST /vip/release": rollout.VIPReleased{Released: tc.held}})
		r := runOpts(t, Options{Socket: serveAgent(t, nil), VIPSocket: vip}, "vip-release", nil)
		if !ok(r) || r.GetMessage() != tc.want || r.GetFacts().AsMap()["released"] != tc.held {
			t.Errorf("vip-release of a holder %v: %v", tc.held, r)
		}
	}
}

// TestVIPResume proves that vip-resume asks chalkos-k8s vip on its own socket and reports whether
// the node had stood down. It answers OK also if it cannot end the stand-down, because an error
// would keep the node held.
func TestVIPResume(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.sock")
	refusing := filepath.Join(t.TempDir(), "refusing.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: refusing, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	// A process that was killed leaves its socket behind.
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	answers := func(resumed bool) string {
		return serveAgent(t, map[string]any{"POST /vip/resume": rollout.VIPResumed{Resumed: resumed}})
	}
	for name, tc := range map[string]struct {
		socket  string
		resumed bool
		want    string
	}{
		"stood down":        {answers(true), true, "takes part in the VIP election again"},
		"did not":           {answers(false), false, "it did not stand down"},
		"no socket":         {missing, false, "chalkos-k8s vip does not run, so the node does not stand down"},
		"nobody listens":    {refusing, false, "chalkos-k8s vip does not run, so the node does not stand down"},
		"an error answered": {serveAgent(t, nil), false, "could not end the stand-down: no such endpoint; it ends by itself within 10m0s"},
	} {
		r := runOpts(t, Options{Socket: missing, VIPSocket: tc.socket}, "vip-resume", nil)
		if !ok(r) || r.GetMessage() != tc.want || r.GetFacts().AsMap()["resumed"] != tc.resumed {
			t.Errorf("%s: %v, want OK with %q", name, r, tc.want)
		}
	}
}
