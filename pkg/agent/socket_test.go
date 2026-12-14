package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/testwait"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// The agent's socket says a delivery should wait while the node adds its etcd member, and not
// while it waits for the cluster or does not join.
func TestBusy(t *testing.T) {
	n := kubernetesNode(t, k8s.KindControlPlane, true)
	a := &Agent{k: n.k}
	path := filepath.Join(t.TempDir(), "agent.sock")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- a.Serve(ctx, path) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	// The server may not listen yet.
	testwait.Eventually(t, "the agent's socket", func() bool {
		_, err := AskBusy(context.Background(), path)
		return err == nil
	})
	ask := func() string {
		t.Helper()
		busy, err := AskBusy(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		return busy
	}
	if busy := ask(); busy != "" {
		t.Errorf("a node that does not join: busy %q", busy)
	}
	if err := n.k.state.MarkJoining("https://192.168.100.11:6443"); err != nil {
		t.Fatal(err)
	}
	n.k.mu.Lock()
	n.k.joining, n.k.joinStep = true, "promote the learner"
	n.k.mu.Unlock()
	if busy := ask(); !strings.Contains(busy, "joining the cluster's etcd: promote the learner") {
		t.Errorf("a joining node: busy %q", busy)
	}
	n.k.mu.Lock()
	n.k.joinWaiting = true
	n.k.mu.Unlock()
	if busy := ask(); busy != "" {
		t.Errorf("a node that waits for the cluster: busy %q", busy)
	}
}
