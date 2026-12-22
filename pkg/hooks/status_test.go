package hooks

import (
	"reflect"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/hook/display"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// TestStatusBlocks proves that a healthy control plane shows its part in the cluster, versions, VIP
// and etcd without a problem, and that everything wrong gets its own problem block.
func TestStatusBlocks(t *testing.T) {
	healthy := agent.StatusAnswer{
		Status: agent.Status{Kind: "controlplane", Phase: agent.PhaseBootstrapped, State: "bootstrapped", NodeReady: "True",
			APIServerVersion: "v1.37.3", KubeletVersion: "v1.37.3", ControlPlanePods: "current", ControlPlane: "current", ControlPlaneCurrent: true,
			VIP: "holder of 192.168.100.10"},
		Etcd: &agent.EtcdFact{Member: true, Voter: true, Leader: true, ClusterID: "8f3a1c62d0e94b17"},
	}
	want := []display.Block{
		{Line: "kubernetes: control plane, bootstrapped"},
		{Line: "node ready: True"},
		{Line: "versions: API server v1.37.3, kubelet v1.37.3, control-plane pods current"},
		{Line: "control plane: current"},
		{Line: "vip: holder of 192.168.100.10"},
		{Line: "etcd: voter, leader, cluster 8f3a1c62d0e94b17"},
	}
	if got := StatusBlocks(healthy).Blocks; !reflect.DeepEqual(got, want) {
		t.Errorf("a healthy control plane:\n%+v\nwant\n%+v", got, want)
	}

	broken := agent.StatusAnswer{
		Status: agent.Status{Kind: "worker", Phase: agent.PhaseJoined, State: "joined", NodeReady: "False", NodeReadyReason: "KubeletNotReady",
			NodeReadyMessage: "CNI not ready", KubeletVersion: "v1.37.3", PodsNotRunningTotal: 3,
			PodsNotRunning: []*agent.NodePod{{Namespace: "kube-system", Name: "kube-proxy-x", Phase: "Pending", Reason: "ImagePullBackOff"}, {Namespace: "default", Name: "web", Phase: "Failed"}}},
	}
	want = []display.Block{
		{Line: "kubernetes: worker, joined"},
		{Line: "node ready: False (KubeletNotReady: CNI not ready)", Problem: true},
		{Line: "versions: API server unknown, kubelet v1.37.3"},
		{Line: "3 pods not running:", Problem: true, Table: &display.Table{
			Columns: []string{"POD", "PHASE", "REASON"},
			Rows:    [][]string{{"kube-system/kube-proxy-x", "Pending", "ImagePullBackOff"}, {"default/web", "Failed", "-"}, {"and 1 more", "", ""}},
		}},
	}
	if got := StatusBlocks(broken).Blocks; !reflect.DeepEqual(got, want) {
		t.Errorf("a worker with problems:\n%+v\nwant\n%+v", got, want)
	}

	if got := StatusBlocks(agent.StatusAnswer{Status: agent.Status{Phase: agent.PhaseNoCluster, State: "no cluster"}}).Blocks; !reflect.DeepEqual(got, []display.Block{{Line: "kubernetes: no cluster"}}) {
		t.Errorf("a node of no cluster: %+v", got)
	}
	etcdDown := healthy
	etcdDown.Etcd, etcdDown.EtcdError = nil, "ask etcd at https://127.0.0.1:2379: deadline exceeded"
	if got := StatusBlocks(etcdDown).Blocks; got[len(got)-1] != (display.Block{Line: "etcd: unknown: ask etcd at https://127.0.0.1:2379: deadline exceeded", Problem: true}) {
		t.Errorf("a control plane whose member does not answer: %+v", got)
	}
	vipUnknown := healthy
	vipUnknown.VIP = "unknown: the address dump was interrupted 3 times"
	if got := StatusBlocks(vipUnknown).Blocks; got[4] != (display.Block{Line: "vip: unknown: the address dump was interrupted 3 times", Problem: true}) {
		t.Errorf("a control plane that cannot tell whether it holds the VIP: %+v", got[4])
	}
	wrongSource := healthy
	wrongSource.WrongSources = []agent.WrongSource{
		{Peer: "cp2", Address: "fd00::12", Source: "fd00::5054:ff:fe12:3456", NodeAddress: "fd00::11"},
		{Peer: "cp3", Address: "10.0.0.13", Source: "10.0.0.200"},
	}
	wantBlock := display.Block{
		Line:    "source address: reaches etcd peers from an address its certificates lack, which etcd refuses; see " + agent.SourceAddressDocs,
		Problem: true,
		Table: &display.Table{
			Columns: []string{"PEER", "ADDRESS", "SOURCE", "NODE ADDRESS"},
			Rows:    [][]string{{"cp2", "fd00::12", "fd00::5054:ff:fe12:3456", "fd00::11"}, {"cp3", "10.0.0.13", "10.0.0.200", "-"}},
		},
	}
	if got := StatusBlocks(wrongSource).Blocks; !reflect.DeepEqual(got[len(got)-1], wantBlock) {
		t.Errorf("a control plane that reaches its peers from another address: %+v", got[len(got)-1])
	}
}

// TestStatusHook proves that the hook returns the agent's status as blocks, and a problem block if
// the agent does not answer.
func TestStatusHook(t *testing.T) {
	socket := serveAgent(t, map[string]any{"GET /status": map[string]any{"kind": "worker", "phase": "joined", "state": "joined", "nodeReady": "True"}})
	r := run(t, socket, "status")
	blocks, _ := r.GetFacts().AsMap()["blocks"].([]any)
	if !ok(r) || len(blocks) != 3 || blocks[0].(map[string]any)["line"] != "kubernetes: worker, joined" {
		t.Errorf("status: %v", r)
	}
	r = run(t, serveAgent(t, map[string]any{}), "status")
	blocks, _ = r.GetFacts().AsMap()["blocks"].([]any)
	if !ok(r) || len(blocks) != 1 || blocks[0].(map[string]any)["problem"] != true {
		t.Errorf("status without an agent: %v", r)
	}
}
