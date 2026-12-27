package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	"github.com/chalkos-dev/chalkos/pkg/config"
)

// testNode is an agent of a test node. The test writes the node's Addon documents to addons.
type testNode struct {
	k      *side
	addons []config.Document
}

// bootstrapped is the result of a bootstrap: how many objects the control plane applied.
type bootstrapped struct{ Applied int }

// Bootstrap bootstraps the node the way the bootstrap hook does.
func (n *testNode) Bootstrap(ctx context.Context) (bootstrapped, error) {
	applied, err := (&Agent{k: n.k}).Bootstrap(ctx)
	return bootstrapped{applied}, err
}

// Status returns the node's Kubernetes status and fails the test without one.
func (n *testNode) Status(t *testing.T) *Status {
	t.Helper()
	st, err := n.k.status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Stop stops the agent's loops for good.
func (n *testNode) Stop() { n.k.stop() }

// kubernetesNode returns the agent of a test node of the kind, with hooks that contact no cluster.
// share gives it materials.
func kubernetesNode(t *testing.T, kind string, share bool) *testNode {
	t.Helper()
	root := t.TempDir()
	paths := kubernetestest.Paths(root, filepath.Join(root, "state"))
	n := &testNode{}
	n.k = newSide(Options{
		Paths:       paths,
		ImageFile:   kubernetestest.ImageFile(paths),
		ClusterFile: kubernetestest.ClusterFile(root),
		BootIDFile:  filepath.Join(root, "boot_id"),
		TasksDir:    filepath.Join(root, "tasks"),
		Hooks: Hooks{
			Addons:            func() ([]config.Document, error) { return n.addons, nil },
			Objects:           kubernetestest.NoObjects,
			ControlPlane:      kubernetestest.AppliedAtOnce,
			Node:              kubernetestest.NodeReady,
			Pods:              kubernetestest.NoPods,
			EtcdEndpoints:     kubernetestest.NoEtcdEndpoints,
			ClusterAnswers:    kubernetestest.NoClusterAnswers,
			CheckControlPlane: kubernetestest.ControlPlaneCurrent,
			APIClient:         kubernetestest.EmptyAPIServer,
			// Without this, the agent would ask the containerd of the machine that runs the tests.
			ForcedEtcdRuns: func(context.Context) (bool, error) { return false, nil },
		},
	})
	t.Cleanup(n.Stop)
	kubernetestest.WriteNode(t, paths, kind, share)
	write(t, n.k.o.BootIDFile, kubernetestest.BootID+"\n")
	return n
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
