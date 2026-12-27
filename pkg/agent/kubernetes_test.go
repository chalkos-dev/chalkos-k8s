package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/manifests"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/chalkd/renewal"
	"github.com/chalkos-dev/chalkos/pkg/chalkd/renewal/renewaltest"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

func TestBootstrap(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	if s.Status(t).AddonsApplied {
		t.Error("the add-ons are applied before the bootstrap")
	}
	resp, err := s.Bootstrap(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Applied != 19 {
		t.Errorf("applied %d objects", resp.Applied)
	}
	if !s.Status(t).AddonsApplied {
		t.Error("the add-ons are not applied after the bootstrap")
	}
	p := s.k.state
	if m, _, err := p.ReadMembership(); err != nil || m != knode.MembershipBootstrapped {
		t.Errorf("membership = %v, %v", m, err)
	}
	entries, _ := os.ReadDir(p.Manifests())
	if len(entries) != 4 {
		t.Errorf("static pods %v", entries)
	}
	if pin, err := p.ReadPin(); err != nil || len(pin) != 1 || pin[0].String() != "192.168.100.11" {
		t.Errorf("pin = %v, %v, want the node's address", pin, err)
	}
	_, err = s.Bootstrap(context.Background())
	if !errors.Is(err, ErrBootstrappedAlready) {
		t.Errorf("second bootstrap: %v, want ErrBootstrappedAlready", err)
	}
}

// failBootstrapAfterMarker bootstraps the node while a file is in the place of the static pods'
// directory. The node is then marked as bootstrapped, but has no static pods and runs no loops. The
// returned function removes the file.
func failBootstrapAfterMarker(t *testing.T, s *testNode) (repair func()) {
	t.Helper()
	p := s.k.state
	if err := os.RemoveAll(p.Manifests()); err != nil {
		t.Fatal(err)
	}
	write(t, p.Manifests(), "")
	if _, err := s.Bootstrap(context.Background()); err == nil || !strings.Contains(err.Error(), "render the static pods") {
		t.Fatalf("bootstrap = %v, want an error from rendering the static pods", err)
	}
	if m, _, err := p.ReadMembership(); err != nil || m != knode.MembershipBootstrapped {
		t.Fatalf("membership = %v, %v after the failed bootstrap", m, err)
	}
	return func() {
		if err := os.Remove(p.Manifests()); err != nil {
			t.Fatal(err)
		}
	}
}

// checkControlPlaneStarts waits until the control plane's loop applied its objects, and checks that
// the static pods are rendered.
func checkControlPlaneStarts(t *testing.T, s *testNode) {
	t.Helper()
	testwait.Eventually(t, "the control plane's loop to apply its objects", func() bool { return s.Status(t).AddonsApplied })
	if entries, err := os.ReadDir(s.k.state.Manifests()); err != nil || len(entries) != 4 {
		t.Errorf("static pods %v, %v, want 4", entries, err)
	}
}

// The bootstrap hook asks again after a bootstrap that failed. If the marker is already written, the
// next bootstrap reports the error while its cause lasts, and then starts the control plane.
func TestBootstrapResumesAfterItsMarker(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	repair := failBootstrapAfterMarker(t, s)
	if _, err := s.Bootstrap(context.Background()); err == nil || errors.Is(err, ErrBootstrappedAlready) || !strings.Contains(err.Error(), "render the static pods") {
		t.Errorf("bootstrap while the cause lasts: %v, want an error from rendering the static pods", err)
	}
	repair()
	if _, err := s.Bootstrap(context.Background()); !errors.Is(err, ErrBootstrappedAlready) {
		t.Errorf("bootstrap after the repair: %v, want ErrBootstrappedAlready", err)
	}
	checkControlPlaneStarts(t, s)
}

// An agent that starts after such a failure starts the control plane without another bootstrap.
func TestAgentStartResumesBootstrap(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	repair := failBootstrapAfterMarker(t, s)
	repair()
	s.k.startLoops()
	checkControlPlaneStarts(t, s)
}

// A leave holds the membership lock while it stops the control plane. A bootstrap in the meantime
// must not start it again.
func TestBootstrapDuringLeaveStartsNothing(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	repair := failBootstrapAfterMarker(t, s)
	repair()
	k := s.k
	k.membership.Lock()
	defer k.membership.Unlock()
	if _, err := s.Bootstrap(context.Background()); !errors.Is(err, ErrBootstrappedAlready) {
		t.Errorf("bootstrap during a leave: %v, want ErrBootstrappedAlready", err)
	}
	if entries, err := os.ReadDir(k.state.Manifests()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("static pods %v, %v, want none", entries, err)
	}
	k.mu.Lock()
	started := k.started
	k.mu.Unlock()
	if started {
		t.Error("the control plane's loop started during a leave")
	}
}

func TestBootstrapRefusals(t *testing.T) {
	worker := kubernetesNode(t, k8s.KindWorker, true)
	noShare := kubernetesNode(t, k8s.KindControlPlane, false)
	etcdData := kubernetesNode(t, k8s.KindControlPlane, true)
	write(t, filepath.Join(etcdData.k.state.EtcdData, "member", "snap", "db"), "")
	noAddress := kubernetesNode(t, k8s.KindControlPlane, true)
	kubernetestest.WithoutAddress(t, noAddress.k.state.Paths, "no node address matches validSubnets 192.168.100.0/24 (the node has 10.0.2.15 on eth0)")
	// This preparation has picked the address but is still writing the certificates.
	preparing := kubernetesNode(t, k8s.KindControlPlane, true)
	if err := os.Remove(preparing.k.state.PreparedMarker()); err != nil {
		t.Fatal(err)
	}
	otherKind := kubernetesNode(t, k8s.KindControlPlane, false)
	kubernetestest.OtherKindsMaterials(t, otherKind.k.state.Paths)
	noFirewall := kubernetesNode(t, k8s.KindControlPlane, true)
	kubernetestest.WithoutFirewall(t, noFirewall.k.state.Paths)
	for name, tc := range map[string]struct {
		s    *testNode
		want string
	}{
		"worker":                {worker, "is a worker"},
		"no materials":          {noShare, "no Kubernetes materials"},
		"etcd with data":        {etcdData, "holds etcd data"},
		"no address":            {noAddress, "no node address matches validSubnets 192.168.100.0/24"},
		"preparing":             {preparing, "the node's Kubernetes files are not prepared yet; see the journal of k8s-prepare.service"},
		"share of another kind": {otherKind, "preparation failed: the node's materials are a worker's, but its config gives it the type controlplane"},
		"firewall":              {noFirewall, "preparation failed: accept VXLAN to the node's address: exit status 1"},
	} {
		var before map[string]string
		if k := tc.s.k; k != nil {
			before = files(t, k.state.StateDir, k.state.RunDir, k.state.EtcdData)
		}
		_, err := tc.s.Bootstrap(context.Background())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if k := tc.s.k; k != nil {
			if after := files(t, k.state.StateDir, k.state.RunDir, k.state.EtcdData); !maps.Equal(before, after) {
				t.Errorf("%s: the refused bootstrap changed the files: %v, then %v", name, before, after)
			}
		}
	}
}

// files describes the files under dirs by their size, mode and modification time.
func files(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			found[path] = fmt.Sprintf("%d %v %v", info.Size(), info.Mode(), info.ModTime())
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return found
}

func TestBootstrapReturnsBeforeManifestsApplied(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		s.k.hooks.ControlPlane = func(ctx context.Context, _ kpki.Secrets, _ func(int)) error { <-ctx.Done(); return ctx.Err() }
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := s.Bootstrap(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want deadline exceeded", err)
		}
		// The node stays committed, so it never initialises a second cluster.
		if m, _, _ := s.k.state.ReadMembership(); m != knode.MembershipBootstrapped {
			t.Error("the node lost its bootstrap marker")
		}
	})
}

// A delivery that changes the cluster's settings runs the restart action. If a bootstrap is waiting
// for the add-ons then, it keeps waiting, and the newly started loop applies them.
func TestRestartDuringBootstrap(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		apply := make(chan struct{})
		s.k.hooks.ControlPlane = func(ctx context.Context, _ kpki.Secrets, applied func(int)) error {
			select {
			case <-apply:
				applied(3)
			case <-ctx.Done():
			}
			<-ctx.Done()
			return ctx.Err()
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		type result struct {
			applied int
			err     error
		}
		bootstrapped := make(chan result, 1)
		go func() {
			resp, err := s.Bootstrap(ctx)
			bootstrapped <- result{resp.Applied, err}
		}()
		synctest.Wait()
		s.k.restart(context.Background())
		close(apply)
		start := time.Now()
		r := <-bootstrapped
		if r.err != nil || r.applied != 3 {
			t.Errorf("bootstrap = %d applied, %v, want 3", r.applied, r.err)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("the bootstrap returned %v after the add-ons were applied", d)
		}
	})
}

// The status says that the add-ons are applied once the control plane's loop applied them. After a
// restart of the loops or of chalkd, the new loop has to apply them first. A reload of the loop
// does not reset the status.
func TestAddonsAppliedByTheRunningLoop(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		apply := make(chan struct{})
		controlPlane := func(ctx context.Context, _ kpki.Secrets, applied func(int)) error {
			select {
			case <-apply:
				applied(3)
			case <-ctx.Done():
			}
			<-ctx.Done()
			return ctx.Err()
		}
		s.k.hooks.ControlPlane = controlPlane
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		bootstrapped := make(chan error, 1)
		go func() {
			_, err := s.Bootstrap(ctx)
			bootstrapped <- err
		}()
		synctest.Wait()
		if st := s.Status(t); st.Phase != PhaseBootstrapped || st.AddonsApplied {
			t.Errorf("before the loop applied them: phase %v, add-ons applied %v", st.Phase, st.AddonsApplied)
		}
		apply <- struct{}{}
		if err := <-bootstrapped; err != nil {
			t.Fatal(err)
		}
		if !s.Status(t).AddonsApplied {
			t.Error("the add-ons are not applied after the bootstrap")
		}

		s.k.reloadControlPlane()
		synctest.Wait()
		if !s.Status(t).AddonsApplied {
			t.Error("the add-ons are not applied after a reload")
		}
		apply <- struct{}{}

		s.k.restart(context.Background())
		synctest.Wait()
		if s.Status(t).AddonsApplied {
			t.Error("the add-ons are applied after a restart before the loop applied them again")
		}
		apply <- struct{}{}
		synctest.Wait()
		if !s.Status(t).AddonsApplied {
			t.Error("the add-ons are not applied once the loop applied them again")
		}

		// Restart the agent: a new one over the same files. Copy only the hooks the test set.
		// newSide fills the others with methods of its own side, and those of s.k would use the
		// stopped side's state.
		s.Stop()
		h := s.k.hooks
		again := &testNode{k: newSide(Options{
			Paths:       s.k.state.Paths,
			ImageFile:   s.k.o.ImageFile,
			ClusterFile: s.k.o.ClusterFile,
			Hooks: Hooks{
				Addons: h.Addons, Objects: h.Objects, ControlPlane: controlPlane, Node: h.Node, Pods: h.Pods,
				EtcdEndpoints: h.EtcdEndpoints, ClusterAnswers: h.ClusterAnswers,
				CheckControlPlane: h.CheckControlPlane, APIClient: h.APIClient, ForcedEtcdRuns: h.ForcedEtcdRuns,
			},
		})}
		t.Cleanup(again.Stop)
		again.k.startLoops()
		synctest.Wait()
		if st := again.Status(t); st.Phase != PhaseBootstrapped || st.AddonsApplied {
			t.Errorf("after chalkd started again: phase %v, add-ons applied %v", st.Phase, st.AddonsApplied)
		}
		apply <- struct{}{}
		synctest.Wait()
		if !again.Status(t).AddonsApplied {
			t.Error("the add-ons are not applied once the loop of the chalkd started again applied them")
		}
	})
}

// readyServer returns an API server whose /readyz answers ok once ready is set.
func readyServer(t *testing.T, ready *atomic.Bool) *rest.Config {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" && ready.Load() {
			io.WriteString(w, "ok")
			return
		}
		http.Error(w, "not ready", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	return &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{CAData: ca}}
}

func TestEtcdInitialisedAfterReadiness(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	var ready atomic.Bool
	cfg := readyServer(t, &ready)
	c, err := k8s.ReadCluster(k.state.Cluster)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := k.applyOnce(ctx, c, cfg); err == nil {
		t.Fatal("applied without a ready API server")
	}
	if initialised, err := k.state.EtcdInitialised(); err != nil || initialised {
		t.Fatalf("before readiness: initialised = %v, %v", initialised, err)
	}

	ready.Store(true)
	// The objects fail, so applying fails after the API server is already ready.
	if _, err := k.applyOnce(context.Background(), c, cfg); err == nil {
		t.Fatal("applied objects that fail")
	}
	if initialised, err := k.state.EtcdInitialised(); err != nil || !initialised {
		t.Errorf("after readiness: initialised = %v, %v", initialised, err)
	}
}

func TestStatusEtcdDataMissing(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	p := s.k.state
	write(t, p.BootstrappedMarker(), "")
	write(t, p.EtcdInitialisedMarker(), "")
	if got := s.Status(t).State; got != "etcd data missing: restore etcd or reinstall the node" {
		t.Errorf("state %q", got)
	}
}

// The control plane's loop restarts after an error and reads the share from the credentials again.
func TestControlPlaneLoopRestarts(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		k := s.k
		replaced := kubernetestest.Materials(t, k8s.KindControlPlane, "n1")
		want, err := kpki.ReadSecrets(materials.Reader(replaced))
		if err != nil {
			t.Fatal(err)
		}
		var runs atomic.Int32
		var second kpki.Secrets
		k.hooks.ControlPlane = func(_ context.Context, share kpki.Secrets, applied func(int)) error {
			if runs.Add(1) == 1 {
				kubernetestest.WriteMaterials(t, k.state.Paths, replaced)
				return errors.New("the API server went away")
			}
			second = share
			applied(19)
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		resp, err := s.Bootstrap(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Applied != 19 || runs.Load() != 2 {
			t.Errorf("applied %d objects after %d runs", resp.Applied, runs.Load())
		}
		if second.CA.Certificate != want.CA.Certificate {
			t.Error("the restarted loop did not read the share again")
		}
	})
}

// At boot chalkd starts before the preparation, and the control plane's loop waits for it.
func TestControlPlaneLoopWaitsForPreparation(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		k := s.k
		p := k.state
		write(t, p.BootstrappedMarker(), "")
		write(t, p.Pin(), "192.168.100.11\n")
		if err := os.Remove(p.PreparedMarker()); err != nil {
			t.Fatal(err)
		}
		runs := make(chan struct{}, 1)
		k.hooks.ControlPlane = func(ctx context.Context, _ kpki.Secrets, _ func(int)) error {
			select {
			case runs <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		}
		k.startLoops()
		// Leave time for several failed attempts of the loop.
		time.Sleep(time.Minute)
		synctest.Wait()
		select {
		case <-runs:
			t.Fatal("the control plane's loop ran before the node's files were prepared")
		default:
		}
		if err := p.Prepare(time.Now(), kubernetestest.NodeIP("192.168.100.11"), nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-runs:
		case <-time.After(time.Hour):
			t.Fatal("the control plane's loop did not start once the node's files were prepared")
		}
	})
}

func TestCredentialIsShortLived(t *testing.T) {
	share := kubernetestest.Secrets(t, k8s.KindControlPlane, "n1")
	clock := time.Now()
	c := newCredential(share, func() time.Time { return clock })
	first, err := c.GetClientCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := first.Leaf.NotAfter.Sub(clock); d < 59*time.Minute || d > time.Hour {
		t.Errorf("the certificate expires after %v, want an hour", d)
	}
	if !slices.Equal(first.Leaf.Subject.Organization, []string{kpki.MastersGroup}) {
		t.Errorf("groups %v", first.Leaf.Subject.Organization)
	}

	clock = clock.Add(29 * time.Minute)
	if again, err := c.GetClientCertificate(nil); err != nil || again != first {
		t.Errorf("issued again before half the lifetime passed: %v", err)
	}
	clock = clock.Add(2 * time.Minute)
	next, err := c.GetClientCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if next == first || !next.Leaf.NotAfter.After(first.Leaf.NotAfter) {
		t.Error("not issued again after half the lifetime passed")
	}
	if !c.rotated() || c.rotated() {
		t.Error("the replaced certificate's connections are not closed exactly once")
	}
}

// Once chalkd stops, a late startLoops or reloadControlPlane, for example from ApplyConfig, starts
// no loop.
func TestStartAfterStopDoesNothing(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	p := k.state
	k.stop()
	// The node is not bootstrapped, so this would start the join.
	k.startLoops()
	k.reloadControlPlane()
	write(t, p.BootstrappedMarker(), "")
	write(t, p.Pin(), "192.168.100.11\n")
	k.startLoops()
	k.reloadControlPlane()
	// Both calls decide under k.mu, and a loop only runs in a group they create.
	k.mu.Lock()
	started, joining, group := k.started, k.joining, k.group
	k.mu.Unlock()
	if started || joining || group != nil {
		t.Errorf("after Stop: started %v, joining %v, loops %v", started, joining, group != nil)
	}
}

// A reload starts the control plane's loop again only after the previous one ended.
func TestReloadWaitsForTheLoopToEnd(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		k := s.k
		write(t, k.state.BootstrappedMarker(), "")
		write(t, k.state.Pin(), "192.168.100.11\n")
		events := make(chan string, 4)
		k.hooks.ControlPlane = func(ctx context.Context, _ kpki.Secrets, applied func(int)) error {
			events <- "start"
			applied(1)
			<-ctx.Done()
			// This loop takes a while to end. The next one must not start before that.
			time.Sleep(50 * time.Millisecond)
			events <- "end"
			return ctx.Err()
		}
		k.startLoops()
		synctest.Wait()
		k.reloadControlPlane()
		time.Sleep(time.Second)
		synctest.Wait()
		var got []string
		for len(events) > 0 {
			got = append(got, <-events)
		}
		if want := []string{"start", "end", "start"}; !slices.Equal(got, want) {
			t.Errorf("events %v, want %v", got, want)
		}
	})
}

func TestControlPlaneRenewsItsCertificates(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	if _, err := s.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	k := s.k
	k.mu.Lock()
	leaves := k.leaves
	k.mu.Unlock()
	if leaves == nil {
		t.Fatal("a bootstrapped control plane does not renew its certificates")
	}
	due, expires, err := leaves.Due(time.Now())
	if err != nil || due {
		t.Fatalf("due %v, %v with new certificates", due, err)
	}
	// A renewal is due once a third of a year remains.
	if due, _, _ := leaves.Due(expires.Add(-130 * 24 * time.Hour)); due {
		t.Error("due with 130 days left")
	}
	if due, _, _ := leaves.Due(expires.Add(-100 * 24 * time.Hour)); !due {
		t.Error("not due with 100 days left")
	}
	apiServer := filepath.Join(k.state.PKI, kpki.FileAPIServer)
	before, _ := os.ReadFile(apiServer)
	noEtcd(k)
	if err := leaves.Renew(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(apiServer); bytes.Equal(after, before) {
		t.Error("the API server's certificate was not issued again")
	}
	if k.leavesProblem() != "" {
		t.Errorf("problem = %q", k.leavesProblem())
	}
}

// staleStaticPod makes the API server's static pod refer to other certificates than the current
// ones, as after a renewal that was interrupted before it rendered the pods. It returns the
// manifest.
func staleStaticPod(t *testing.T, p knode.State) string {
	t.Helper()
	path := filepath.Join(p.Manifests(), "kube-apiserver.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pod corev1.Pod
	if err := json.Unmarshal(data, &pod); err != nil {
		t.Fatal(err)
	}
	pod.Annotations[manifests.CertificatesAnnotation] = "the certificates before"
	stale, err := json.MarshalIndent(&pod, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(stale))
	return string(data)
}

func TestControlPlaneRendersStaleStaticPods(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	if _, err := s.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	k := s.k
	p := k.state
	k.mu.Lock()
	leaves := k.leaves
	k.mu.Unlock()
	apiServer := filepath.Join(p.PKI, kpki.FileAPIServer)
	before, _ := os.ReadFile(apiServer)

	// The renewal is due at once and renders the pods, without issuing certificates again.
	noEtcd(k)
	rendered := staleStaticPod(t, p)
	if due, _, err := leaves.Due(time.Now()); err != nil || !due {
		t.Errorf("due %v, %v with stale static pods, want due", due, err)
	}
	if err := leaves.Renew(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(p.Manifests(), "kube-apiserver.json")); string(got) != rendered {
		t.Error("the renewal did not render the stale static pod")
	}
	if after, _ := os.ReadFile(apiServer); !bytes.Equal(after, before) {
		t.Error("the renewal issued certificates again while the pods ran on the previous ones")
	}

	// The control plane's loop renders the static pods when it starts.
	k.stopLoops(context.Background())
	staleStaticPod(t, p)
	k.startLoops()
	testwait.Eventually(t, "the stale static pod to be rendered", func() bool {
		data, _ := os.ReadFile(filepath.Join(p.Manifests(), "kube-apiserver.json"))
		return string(data) == rendered
	})
}

// Stopping the loops, as before the node leaves etcd, waits for a running renewal of the control
// plane's certificates, because that would render static pods.
func TestStopLoopsWaitsForTheCertificateRenewal(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		k := s.k
		entered, release := make(chan struct{}), make(chan struct{})
		k.leaves = renewal.New("test", func(time.Time) (bool, time.Time, error) {
			return true, time.Time{}, nil
		}, func(context.Context, time.Time) error {
			close(entered)
			<-release
			return nil
		})
		write(t, k.state.BootstrappedMarker(), "")
		write(t, k.state.Pin(), "192.168.100.11\n")
		k.startLoops()
		k.leaves.Force()
		select {
		case <-entered:
		case <-time.After(time.Hour):
			t.Fatal("the renewal did not run")
		}
		stopped := make(chan struct{})
		go func() { k.stopLoops(context.Background()); close(stopped) }()
		synctest.Wait()
		select {
		case <-stopped:
			t.Error("the loops stopped while a renewal still ran")
		default:
		}
		close(release)
		synctest.Wait()
		select {
		case <-stopped:
		default:
			t.Error("the loops did not stop once the renewal ended")
		}
	})
}

// TestObjectsAreTheAddOnsThenTheAddonDocuments checks that chalkd applies the add-ons it renders
// for the cluster first and then the objects of the stored Addon documents.
func TestObjectsAreTheAddOnsThenTheAddonDocuments(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, false)
	k := newSide(Options{Hooks: Hooks{Addons: func() ([]config.Document, error) { return s.addons, nil }}})
	c, err := k8s.ReadCluster(s.k.state.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := config.Parse(strings.NewReader(`apiVersion: k8s.chalkos.dev/v1alpha1
kind: Addon
metadata: {name: apps}
spec: {objects: [{apiVersion: v1, kind: Namespace, metadata: {name: apps}}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	s.addons = docs
	objects, err := k.hooks.Objects(c)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(objects); n < 2 || objects[0]["kind"] != "ClusterRoleBinding" || objects[n-1]["kind"] != "Namespace" {
		t.Errorf("objects = %v", objects)
	}
}

// When objects fail to apply, such as those of a bad Addon document, the approver of kubelet
// serving certificates keeps running while the apply is retried.
func TestApproverRunsWhileObjectsFail(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	var ready atomic.Bool
	ready.Store(true)
	cfg := readyServer(t, &ready)
	c, err := k8s.ReadCluster(k.state.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	approving := make(chan struct{})
	k.hooks.Approve = func(ctx context.Context, _ k8s.Cluster, _ *rest.Config) {
		close(approving)
		<-ctx.Done()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- k.serveControlPlane(ctx, c, cfg, func(int) { t.Error("applied objects that fail") })
	}()
	select {
	case <-approving:
	case <-time.After(time.Minute):
		t.Fatal("the approver did not start")
	}
	cancel()
	if err := <-served; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

// The add-ons are applied even when the admission policy for retired names cannot be. The approver
// applies the policy and reports its failures separately. The API server of this test refuses the
// policy by answering nothing but its readiness, and still gets the add-ons.
func TestApplyOnceLeavesTheRevokedNodesToTheApprover(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	var ready atomic.Bool
	ready.Store(true)
	cfg := readyServer(t, &ready)
	c, err := k8s.ReadCluster(k.state.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	k.hooks.Objects = func(k8s.Cluster) ([]map[string]any, error) { return nil, nil }
	if n, err := k.applyOnce(context.Background(), c, cfg); err != nil || n != 0 {
		t.Errorf("applyOnce = %d, %v", n, err)
	}
}

// After a reboot, chalkd's loops start before the preparation wrote the control plane's
// certificates. The renewal waits for these and issues none itself.
func TestControlPlaneRenewalWaitsForThePreparation(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		p := s.k.state
		// RUN is empty after a reboot.
		if err := os.RemoveAll(p.RunDir); err != nil {
			t.Fatal(err)
		}
		r := s.k.controlPlaneRenewal()
		renew := r.Renew
		renewals := 0
		r.Renew = func(ctx context.Context, now time.Time) error {
			renewals++
			return renew(ctx, now)
		}
		s.k.leaves = r
		next := renewaltest.Run(t, r)
		for range 3 {
			next()
			if r.Problem() != "" {
				t.Errorf("problem before the preparation = %q", r.Problem())
			}
		}
		if exists(p.PKI) {
			t.Error("the renewal wrote the control plane's certificates before the preparation")
		}
		// The certificates from the preparation are new, so none is renewed and no static pod
		// restarts.
		if err := p.Prepare(time.Now(), kubernetestest.NodeIP("192.168.100.11"), nil); err != nil {
			t.Fatal(err)
		}
		apiServer := filepath.Join(p.PKI, kpki.FileAPIServer)
		prepared, err := os.ReadFile(apiServer)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			next()
		}
		if renewals != 0 {
			t.Errorf("renewed %d times after the preparation", renewals)
		}
		if after, _ := os.ReadFile(apiServer); string(after) != string(prepared) {
			t.Error("the certificates the preparation wrote were issued again")
		}
		if r.Problem() != "" {
			t.Errorf("problem after the preparation = %q", r.Problem())
		}
	})
}
