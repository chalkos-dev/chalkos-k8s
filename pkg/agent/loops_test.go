package agent

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// TestLoopGroupStop checks that Stop ends the group's context and waits for its loops. It gives up
// on the ones that do not end after one timeout for all of them.
func TestLoopGroupStop(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		g := newLoopGroup()
		var ended atomic.Bool
		g.Go("a loop that ends", func(ctx context.Context) {
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			ended.Store(true)
		})
		release := make(chan struct{})
		defer close(release)
		for range 3 {
			g.Go("a loop that does not end", func(context.Context) { <-release })
		}
		start := time.Now()
		g.Stop(context.Background(), 100*time.Millisecond)
		if !ended.Load() {
			t.Error("Stop returned before the loop that ends ended")
		}
		if d := time.Since(start); d != 100*time.Millisecond {
			t.Errorf("Stop returned after %v, want the timeout of 100ms", d)
		}
	})
}

// Stop also stops waiting when its context ends before the timeout, as in the restart action.
func TestLoopGroupStopEndsWithItsContext(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		g := newLoopGroup()
		release := make(chan struct{})
		defer close(release)
		g.Go("a loop that does not end", func(context.Context) { <-release })
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		start := time.Now()
		g.Stop(ctx, time.Minute)
		if d := time.Since(start); d != 20*time.Millisecond {
			t.Errorf("Stop returned after %v, want the context's 20ms", d)
		}
	})
}

// A join from stopped loops that ends late does not affect the join of the loops started since.
func TestLeftoverJoinLeavesTheNextGeneration(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	// The node is bootstrapped, so the join ends at once.
	write(t, k.state.BootstrappedMarker(), "")
	k.mu.Lock()
	old := k.loops()
	k.joining = true
	k.mu.Unlock()
	k.stopLoops(context.Background())
	k.mu.Lock()
	next := k.loops()
	k.joining = true
	k.mu.Unlock()
	t.Cleanup(func() { k.stopLoops(context.Background()) })
	k.superviseJoin(old.ctx, old)
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.joining || k.group != next {
		t.Errorf("the leftover join changed the next generation: joining %v, its group kept %v", k.joining, k.group == next)
	}
}
