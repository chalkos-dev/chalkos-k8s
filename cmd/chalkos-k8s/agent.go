package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// runAgent runs the command agent, or the command vip if vip is set, until SIGTERM or SIGINT.
// SIGHUP, which the unit's ExecReload= sends, reloads the agent's control-plane loop. systemd is
// notified once the loops have started.
func runAgent(vip bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ready := func() { notify("READY=1") }
	if vip {
		a := agent.New(agent.Options{})
		go func() {
			if err := a.ServeVIP(ctx, agent.VIPSocket); err != nil {
				log.Printf("chalkos-k8s vip: the hooks' socket: %v", err)
			}
		}()
		return a.RunVIP(ctx, ready)
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	reload := make(chan struct{}, 1)
	go func() {
		for range hup {
			select {
			case reload <- struct{}{}:
			default:
			}
		}
	}()
	a := agent.New(agent.Options{NoVIP: true})
	go func() {
		if err := a.Serve(ctx, agent.Socket); err != nil {
			log.Printf("chalkos-k8s agent: the hooks' socket: %v", err)
		}
	}()
	return a.Run(ctx, reload, ready)
}

// notify sends state to systemd's notification socket, like sd_notify. Outside a notify service it
// does nothing.
func notify(state string) {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return
	}
	conn, err := net.Dial("unixgram", addr)
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(state))
}
