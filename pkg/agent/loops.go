package agent

import (
	"context"
	"log"
	"sync"
	"time"
)

// loopGroup runs loops that end together. Each runs in the group's context until Stop ends it.
type loopGroup struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	loops []loop
}

// loop is a loop of a group. name is for the log. The channel is closed once the loop ended.
type loop struct {
	name string
	done chan struct{}
}

func newLoopGroup() *loopGroup {
	ctx, cancel := context.WithCancel(context.Background())
	return &loopGroup{ctx: ctx, cancel: cancel}
}

// Go runs f as the loop name in the group's context. After Stop that context has ended, and Stop
// does not wait for f.
func (g *loopGroup) Go(name string, f func(ctx context.Context)) {
	done := make(chan struct{})
	g.mu.Lock()
	g.loops = append(g.loops, loop{name: name, done: done})
	g.mu.Unlock()
	go func() {
		defer close(done)
		f(g.ctx)
	}()
}

// Stop ends the group's context and waits until all its loops ended, the timeout passed or ctx
// ended. The timeout covers all loops together. It logs the loops that did not end in time.
func (g *loopGroup) Stop(ctx context.Context, timeout time.Duration) {
	g.cancel()
	g.mu.Lock()
	loops := g.loops
	g.mu.Unlock()
	expired := time.After(timeout)
	for i, l := range loops {
		select {
		case <-l.done:
			continue
		case <-expired:
		case <-ctx.Done():
		}
		for _, l := range loops[i:] {
			select {
			case <-l.done:
			default:
				log.Printf("kubernetes: %s did not end in time", l.name)
			}
		}
		return
	}
}
