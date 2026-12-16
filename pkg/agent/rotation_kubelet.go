package agent

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/coreos/go-systemd/v22/dbus"
)

func renewKubeletServing(ctx context.Context, dir string, restart func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, "kubelet-server-*.pem"))
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	if err := restart(ctx); err != nil {
		return fmt.Errorf("restart the kubelet: %w", err)
	}
	log.Print("rotation: the kubelet requests a new serving certificate")
	return nil
}

// restartKubelet restarts kubelet.service through systemd's D-Bus API and waits for the job.
func restartKubelet(ctx context.Context) error {
	conn, err := dbus.NewSystemConnectionContext(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	done := make(chan string, 1)
	if _, err := conn.RestartUnitContext(ctx, "kubelet.service", "replace", done); err != nil {
		return err
	}
	select {
	case result := <-done:
		if result != "done" {
			return fmt.Errorf("the restart of kubelet.service ended %s", result)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
