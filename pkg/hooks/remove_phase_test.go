package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/client"
	chalkosconfig "github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/orchestration"
	"github.com/chalkos-dev/chalkos/pkg/sdk/hookcall"
	"github.com/chalkos-dev/chalkos/pkg/sdk/phase"
	"github.com/chalkos-dev/chalkos/pkg/sdk/simnode"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

// orchestrationVariable is the environment variable with the path of the orchestration descriptor
// that TestRemovePhase and TestRevokePhase read.
const orchestrationVariable = "CHALKOS_K8S_ORCHESTRATION"

// TestRemovePhase proves when the descriptor's remove phase finishes, so that chalkctl node remove
// goes on to retire the node's name, and when it stops. It runs the phase the way chalkctl does, on
// simulated nodes whose hooks give scripted answers. A node whose Node never registered passes the
// drain. A control plane that never joined etcd stops at the leave, because it could still join
// after its name was retired. One without materials keeps the phase at the leave until the command
// is interrupted, because its leave answers RETRY.
//
// The scenarios in modules/k8s/sim cannot cover this, because chalkos's simulator has no run that
// removes a node. The descriptor comes from the image's evaluation. The flake's check go-test
// passes it in, and without it the test is skipped. To run the test by hand:
//
//	nix eval --raw >/tmp/orchestration.json \
//	  .#nixosConfigurations.k8s-<minor>-kvm.config.system.build.chalkosOrchestrationSource
//	CHALKOS_K8S_ORCHESTRATION=/tmp/orchestration.json go test -run TestRemovePhase -v ./pkg/hooks
func TestRemovePhase(t *testing.T) {
	phases := loadPhases(t)

	// The cluster has the control planes cp1 and cp2 and the worker w1. No case removes cp1, so it
	// is the first control plane other than the target and runs every drain.
	const noNode = "DENIED " + agent.ReasonNoNode + " the cluster has no such Node"
	for name, test := range map[string]struct {
		target string
		// drain is cp1's answer, and leave the answer of the target. Empty means OK.
		drain, leave string
		// calls are the hooks that ran, with their node. stopped is the reason of the refusal that
		// stopped the phase. endless says that the phase still repeated a hook when its context
		// ended. Without either the phase finished.
		calls   []string
		stopped string
		endless bool
	}{
		"worker": {
			target: "w1",
			calls:  []string{"drain on cp1"},
		},
		"worker without a Node": {
			target: "w1", drain: noNode,
			calls: []string{"drain on cp1"},
		},
		"control plane": {
			target: "cp2",
			calls:  []string{"drain on cp1", "etcd-leave on cp2"},
		},
		"control plane without a Node": {
			target: "cp2", drain: noNode,
			calls: []string{"drain on cp1", "etcd-leave on cp2"},
		},
		"control plane that left etcd already": {
			target: "cp2", leave: "DENIED " + agent.ReasonLeftEtcd + " the node left etcd already",
			calls: []string{"drain on cp1", "etcd-leave on cp2"},
		},
		"control plane that never joined etcd": {
			target: "cp2", drain: noNode, leave: "DENIED " + agent.ReasonNotEtcdMember + " the node is not an etcd member",
			calls:   []string{"drain on cp1", "etcd-leave on cp2"},
			stopped: agent.ReasonNotEtcdMember,
		},
		"control plane without materials": {
			target: "cp2", drain: noNode, leave: "RETRY 5s the node has no Kubernetes materials",
			calls:   []string{"drain on cp1", "etcd-leave on cp2", "etcd-leave on cp2", "etcd-leave on cp2"},
			endless: true,
		},
		"drain refused for another reason": {
			target: "cp2", drain: "DENIED " + agent.ReasonRefused + " the API server refuses an eviction",
			calls:   []string{"drain on cp1"},
			stopped: agent.ReasonRefused,
		},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t *testing.T) {
				scripts := map[string]map[string][]string{"cp1": {}, "cp2": {}, "w1": {}}
				if test.drain != "" {
					scripts["cp1"]["drain"] = []string{test.drain}
				}
				if test.leave != "" {
					scripts[test.target]["etcd-leave"] = []string{test.leave}
				}
				runner, cluster := phases.lab(t, scripts)

				// The hooks answer at once. Only an endless case waits, and the limit leaves it
				// time for three leaves, at 0, 5 and 10 seconds of the bubble's clock.
				ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
				defer cancel()
				ctx = client.WithFence(ctx, client.Fence{Cluster: "lab", Generation: 1})
				err := runner.Actions(ctx, "remove", orchestration.PlaceStep, phases.bundle.Descriptor.Phases["remove"].Actions, test.target, nil)
				refusal, refused := errors.AsType[*hookcall.Denied](err)
				switch {
				case test.endless:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("the remove phase of %s ended with %v, want it to go on until its context ends", test.target, err)
					}
				case test.stopped == "" && err != nil:
					t.Errorf("the remove phase of %s stopped: %v", test.target, err)
				case test.stopped != "" && (!refused || refusal.Reason != "k8s/"+test.stopped):
					t.Errorf("the remove phase of %s ended with %v, want the reason %s", test.target, err, test.stopped)
				}
				var calls []string
				for _, event := range cluster.History() {
					if event.Kind != simnode.KindHook {
						continue
					}
					calls = append(calls, event.Hook+" on "+event.Node)
					if event.Hook != "drain" {
						continue
					}
					var args rollout.DrainArgs
					if err := json.Unmarshal([]byte(event.Args), &args); err != nil {
						t.Fatal(err)
					}
					if want := (rollout.DrainArgs{Node: test.target, DeleteEmptyDir: true}); args != want {
						t.Errorf("the remove phase of %s drains with %+v, want %+v", test.target, args, want)
					}
				}
				if !slices.Equal(calls, test.calls) {
					t.Errorf("the remove phase of %s called %q, want %q", test.target, calls, test.calls)
				}
			})
		})
	}
}

// TestRevokePhase proves which node the descriptor's revoke phase asks to retire a name. It must not
// be the node of that name: chalkctl node remove runs the phase right after a control plane left
// etcd, while the node is still in the cluster file and its API server has stopped. A cutoff asks
// no node. The test runs like TestRemovePhase.
func TestRevokePhase(t *testing.T) {
	phases := loadPhases(t)
	for name, test := range map[string]struct {
		revoked string
		retired bool
		calls   []string
	}{
		"worker":               {revoked: "w1", retired: true, calls: []string{"revoke on cp1"}},
		"first control plane":  {revoked: "cp1", retired: true, calls: []string{"revoke on cp2"}},
		"second control plane": {revoked: "cp2", retired: true, calls: []string{"revoke on cp1"}},
		"machine that is gone": {revoked: "cp3", retired: true, calls: []string{"revoke on cp1"}},
		"cutoff":               {revoked: "cp1"},
	} {
		t.Run(name, func(t *testing.T) {
			runner, cluster := phases.lab(t, nil)
			ctx := client.WithFence(t.Context(), client.Fence{Cluster: "lab", Generation: 1})
			entry := map[string]any{"name": test.revoked, "issuedBefore": time.Time{}, "retired": test.retired}
			if err := runner.Actions(ctx, "revoke", orchestration.PlaceRevoke, phases.bundle.Descriptor.Phases["revoke"].Actions, "", map[string]any{"entry": entry}); err != nil {
				t.Errorf("the revoke phase for %s stopped: %v", test.revoked, err)
			}
			var calls []string
			for _, event := range cluster.History() {
				if event.Kind != simnode.KindHook {
					continue
				}
				calls = append(calls, event.Hook+" on "+event.Node)
				var args RevokeArgs
				if err := json.Unmarshal([]byte(event.Args), &args); err != nil {
					t.Fatal(err)
				}
				if want := (RevokeArgs{Node: test.revoked, Retired: true}); args != want {
					t.Errorf("the revoke phase asks for %+v, want %+v", args, want)
				}
			}
			if !slices.Equal(calls, test.calls) {
				t.Errorf("the revoke phase for %s called %q, want %q", test.revoked, calls, test.calls)
			}
		})
	}
}

// descriptorPhases are the phases of the image's orchestration descriptor, to run them the way
// chalkctl does on simulated nodes.
type descriptorPhases struct {
	descriptor []byte
	hookTable  []byte
	bundle     *orchestration.Bundle
	compiled   *orchestration.Compiled
}

// loadPhases reads the descriptor that orchestrationVariable names. It skips the test without one.
func loadPhases(t *testing.T) descriptorPhases {
	t.Helper()
	path := os.Getenv(orchestrationVariable)
	if path == "" {
		t.Skipf("%s does not name an orchestration descriptor", orchestrationVariable)
	}
	descriptor, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hookTable := simnode.Table(t, "k8s", New(Options{}).Handlers()...)
	bundle, err := orchestration.Load(descriptor, hookTable)
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := orchestration.Compile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return descriptorPhases{descriptor: descriptor, hookTable: hookTable, bundle: bundle, compiled: compiled}
}

// lab returns a runner for the phases on a simulated cluster of the control planes cp1 and cp2 and
// the worker w1. scripts are the answers of a node's hooks, by the node's and the hook's name.
func (p descriptorPhases) lab(t *testing.T, scripts map[string]map[string][]string) (*phase.Runner, *simnode.Cluster) {
	t.Helper()
	var simulated []*simnode.Node
	runner := &phase.Runner{Compiled: p.compiled, Cluster: "lab", Run: "phase-1", Say: t.Logf}
	for _, node := range []struct{ name, nodeType string }{{"cp1", "controlplane"}, {"cp2", "controlplane"}, {"w1", "worker"}} {
		simulated = append(simulated, &simnode.Node{Name: node.name, Script: scripts[node.name]})
		runner.Nodes = append(runner.Nodes, phase.Node{Name: node.name, Documents: []chalkosconfig.Document{{
			APIVersion: "k8s.chalkos.dev/v1alpha1", Kind: "Node", Name: "default", Object: config(node.nodeType).Documents[0],
		}}})
	}
	cluster := simnode.New("lab", p.descriptor, p.hookTable, simulated...)
	runner.Call = cluster.Call
	return runner, cluster
}
