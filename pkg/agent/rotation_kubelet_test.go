package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// TestRenewKubeletServing checks that the kubelet's serving certificates are removed and the
// kubelet is restarted, on workers too.
func TestRenewKubeletServing(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	restarted := 0
	s.k.hooks.RestartKubelet = func(context.Context) error { restarted++; return nil }
	p := s.k.state
	for _, name := range []string{"kubelet-server-2026-10-08.pem", "kubelet-client-current.pem"} {
		write(t, filepath.Join(p.KubeletPKI, name), "pem")
	}
	if err := os.Symlink("kubelet-server-2026-10-08.pem", filepath.Join(p.KubeletPKI, "kubelet-server-current.pem")); err != nil {
		t.Fatal(err)
	}
	if err := agentOf(s).RenewKubeletServing(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(p.KubeletPKI, "kubelet-server-*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if _, err := os.Stat(filepath.Join(p.KubeletPKI, "kubelet-client-current.pem")); err != nil {
		t.Error("the client certificate was removed")
	}
	if restarted != 1 {
		t.Errorf("the kubelet restarted %d times, want once", restarted)
	}
	// A worker refuses the steps that are only for control planes.
	if _, err := agentOf(s).Encrypted(t.Context()); !refused(err, ReasonNotControlPlane) {
		t.Errorf("a worker counted encrypted objects: %v", err)
	}
}

func TestRenewKubeletServingAfterInterruption(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "kubelet-server-current.pem")
	write(t, file, "cert")
	attempts := 0
	restart := func(context.Context) error {
		attempts++
		if attempts == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := renewKubeletServing(ctx, dir, restart); !errors.Is(err, context.Canceled) || attempts != 0 {
		t.Fatalf("canceled renewal: %d attempts, %v", attempts, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
	if err := renewKubeletServing(t.Context(), dir, restart); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("restart: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("certificate after failed restart: %v", err)
	}
	if err := renewKubeletServing(t.Context(), dir, restart); err != nil || attempts != 2 {
		t.Fatalf("retry: %d attempts, %v", attempts, err)
	}
}
