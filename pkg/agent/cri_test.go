package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	runtime "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/manifests"
)

// fakeContainer is a container of a fakeSandbox.
type fakeContainer struct {
	id      string
	running bool
}

// fakeSandbox is a pod in fakeCRI. Its ID is its name with the prefix sandbox-.
type fakeSandbox struct {
	name, namespace string
	labels          map[string]string
	// source is where the kubelet read the pod from: file, or api for the API server.
	source string
	// forced is set for an etcd with --force-new-cluster.
	forced     bool
	ready      bool
	containers []*fakeContainer
	// lists is how many more times the pod is listed as running after it was stopped.
	lists int
}

func (s *fakeSandbox) id() string { return "sandbox-" + s.name }

// fakeCRI stands in for containerd's CRI. It filters what it lists by the request, like containerd,
// and records the calls that stop something.
type fakeCRI struct {
	runtime.UnimplementedRuntimeServiceServer

	mu        sync.Mutex
	sandboxes []*fakeSandbox
	calls     []string
	// failStops is how many calls of StopContainer fail before the first one succeeds.
	failStops int
}

// staticSandbox returns the pod of the control plane's component with running containers.
func staticSandbox(component string, containers ...string) *fakeSandbox {
	s := &fakeSandbox{name: component, namespace: "kube-system", labels: manifests.Labels(component), source: "file", ready: true}
	for _, id := range containers {
		s.containers = append(s.containers, &fakeContainer{id: id, running: true})
	}
	return s
}

// serveCRI serves a containerd with the pods on a socket and returns it with the socket's path.
func serveCRI(t *testing.T, sandboxes ...*fakeSandbox) (*fakeCRI, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "containerd.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	cri := &fakeCRI{sandboxes: sandboxes}
	srv := grpc.NewServer()
	runtime.RegisterRuntimeServiceServer(srv, cri)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)
	return cri, path
}

func (f *fakeCRI) ListPodSandbox(_ context.Context, req *runtime.ListPodSandboxRequest) (*runtime.ListPodSandboxResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &runtime.ListPodSandboxResponse{}
	for _, s := range f.sandboxes {
		labels := map[string]string{"io.kubernetes.pod.name": s.name, "io.kubernetes.pod.namespace": s.namespace}
		for name, value := range s.labels {
			labels[name] = value
		}
		selected := true
		for name, value := range req.GetFilter().GetLabelSelector() {
			selected = selected && labels[name] == value
		}
		if !selected {
			continue
		}
		state := runtime.PodSandboxState_SANDBOX_NOTREADY
		if s.ready || s.lists > 0 {
			state = runtime.PodSandboxState_SANDBOX_READY
		}
		if !s.ready && s.lists > 0 {
			s.lists--
		}
		annotations := map[string]string{"kubernetes.io/config.source": s.source}
		if s.forced {
			annotations["chalkos.dev/force-new-cluster"] = "true"
		}
		resp.Items = append(resp.Items, &runtime.PodSandbox{
			Id: s.id(), Metadata: &runtime.PodSandboxMetadata{Name: s.name, Namespace: s.namespace}, State: state,
			Labels: labels, Annotations: annotations,
		})
	}
	return resp, nil
}

func (f *fakeCRI) ListContainers(_ context.Context, req *runtime.ListContainersRequest) (*runtime.ListContainersResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	filter := req.GetFilter()
	resp := &runtime.ListContainersResponse{}
	for _, s := range f.sandboxes {
		if filter.GetPodSandboxId() != "" && filter.GetPodSandboxId() != s.id() {
			continue
		}
		for _, c := range s.containers {
			state := runtime.ContainerState_CONTAINER_EXITED
			if c.running {
				state = runtime.ContainerState_CONTAINER_RUNNING
			}
			if filter.GetState() == nil || filter.GetState().GetState() == state {
				resp.Containers = append(resp.Containers, &runtime.Container{Id: c.id, PodSandboxId: s.id(), State: state})
			}
		}
	}
	return resp, nil
}

func (f *fakeCRI) StopContainer(_ context.Context, req *runtime.StopContainerRequest) (*runtime.StopContainerResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStops > 0 {
		f.failStops--
		return nil, errors.New("containerd is busy")
	}
	f.calls = append(f.calls, fmt.Sprintf("stop %s within %ds", req.GetContainerId(), req.GetTimeout()))
	for _, s := range f.sandboxes {
		for _, c := range s.containers {
			if c.id == req.GetContainerId() {
				c.running = false
			}
		}
	}
	return &runtime.StopContainerResponse{}, nil
}

func (f *fakeCRI) StopPodSandbox(_ context.Context, req *runtime.StopPodSandboxRequest) (*runtime.StopPodSandboxResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop "+req.GetPodSandboxId())
	for _, s := range f.sandboxes {
		if s.id() == req.GetPodSandboxId() {
			s.ready = false
			for _, c := range s.containers {
				c.running = false
			}
		}
	}
	return &runtime.StopPodSandboxResponse{}, nil
}

// stopped returns the calls that stopped something.
func (f *fakeCRI) stopped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// criNode returns the Kubernetes side of a node whose containerd listens on the socket.
func criNode(t *testing.T, socket string) *side {
	t.Helper()
	k := newSide(Options{ContainerdSocket: socket, Timing: Timing{Poll: 10 * time.Millisecond}})
	t.Cleanup(k.stop)
	return k
}

// StopStaticPods stops the control plane's static pods and no other pod. Each pod's containers stop
// before its sandbox, with the kubelet's grace period.
func TestStopStaticPods(t *testing.T) {
	t.Parallel()
	apiServer := staticSandbox("kube-apiserver", "apiserver", "apiserver-sidecar")
	// This pod's sandbox ended, but its container still runs.
	scheduler := staticSandbox("kube-scheduler", "scheduler")
	scheduler.ready = false
	// This one ended before.
	old := staticSandbox("kube-controller-manager", "controller-manager")
	old.name, old.ready, old.containers[0].running = "kube-controller-manager-old", false, false
	// These are not the control plane's static pods.
	fromAPI := staticSandbox("etcd-backup", "etcd-backup")
	fromAPI.source = "api"
	otherNamespace := staticSandbox("lookalike", "lookalike")
	otherNamespace.namespace = "default"
	otherStatic := staticSandbox("node-proxy", "node-proxy")
	otherStatic.labels = map[string]string{manifests.LabelComponent: "node-proxy"}
	others := []*fakeSandbox{fromAPI, otherNamespace, otherStatic}
	cri, socket := serveCRI(t, append(others, staticSandbox("etcd", "etcd"), apiServer, scheduler, old)...)

	k := criNode(t, socket)
	if err := k.hooks.StopStaticPods(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := cri.stopped()
	for _, containers := range [][]string{
		{"stop etcd within 30s", "stop sandbox-etcd"},
		{"stop apiserver within 30s", "stop apiserver-sidecar within 30s", "stop sandbox-kube-apiserver"},
		{"stop scheduler within 30s", "stop sandbox-kube-scheduler"},
	} {
		// The pods stop at the same time, so only the order within a pod is fixed.
		sandbox := slices.Index(calls, containers[len(containers)-1])
		for _, call := range containers[:len(containers)-1] {
			if i := slices.Index(calls, call); i < 0 || sandbox < i {
				t.Errorf("calls %q, want %q before %q", calls, call, containers[len(containers)-1])
			}
		}
	}
	if len(calls) != 7 {
		t.Errorf("calls %q, want only those of the three pods that ran", calls)
	}
	for _, s := range others {
		if !s.ready || !s.containers[0].running {
			t.Errorf("%s in %s was stopped", s.name, s.namespace)
		}
	}
}

// StopStaticPods returns once containerd lists no static pod as running any more, and tries again if
// a stop fails.
func TestStopStaticPodsWaitsUntilTheyAreGone(t *testing.T) {
	t.Parallel()
	etcd := staticSandbox("etcd", "etcd")
	etcd.lists = 3
	cri, socket := serveCRI(t, etcd)
	cri.failStops = 2
	if err := criNode(t, socket).hooks.StopStaticPods(context.Background()); err != nil {
		t.Fatal(err)
	}
	cri.mu.Lock()
	defer cri.mu.Unlock()
	if etcd.ready || etcd.lists != 0 || etcd.containers[0].running || cri.failStops != 0 {
		t.Errorf("returned while containerd still lists etcd as running: %+v", etcd)
	}
}

// ForcedEtcdRuns finds an etcd that runs with --force-new-cluster by the annotation of its sandbox. One
// that ended, as before a reboot, does not count.
func TestForcedEtcdRuns(t *testing.T) {
	t.Parallel()
	normal, forced, ended := staticSandbox("etcd", "etcd"), staticSandbox("etcd", "etcd"), staticSandbox("etcd", "etcd")
	forced.forced, ended.forced = true, true
	ended.name = "etcd-before"
	ended.ready, ended.containers[0].running = false, false
	for name, tc := range map[string]struct {
		sandboxes []*fakeSandbox
		want      bool
	}{
		"no pod":                        {nil, false},
		"the usual etcd":                {[]*fakeSandbox{normal}, false},
		"a forced etcd":                 {[]*fakeSandbox{forced}, true},
		"the usual etcd after a forced": {[]*fakeSandbox{ended, normal}, false},
	} {
		_, socket := serveCRI(t, tc.sandboxes...)
		if got, err := criNode(t, socket).hooks.ForcedEtcdRuns(context.Background()); err != nil || got != tc.want {
			t.Errorf("%s: %v, %v, want %v", name, got, err, tc.want)
		}
	}
	if _, err := criNode(t, filepath.Join(t.TempDir(), "none.sock")).hooks.ForcedEtcdRuns(context.Background()); err == nil {
		t.Error("no error without a containerd")
	}
}

// If a pod keeps running until the context ends, or containerd does not answer, StopStaticPods
// fails. The recovery must not start a second etcd beside the running one.
func TestStopStaticPodsFails(t *testing.T) {
	t.Parallel()
	etcd := staticSandbox("etcd", "etcd")
	etcd.lists = 1 << 30
	_, socket := serveCRI(t, etcd)
	for name, socket := range map[string]string{
		"etcd keeps running": socket,
		"no containerd":      filepath.Join(t.TempDir(), "none.sock"),
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := criNode(t, socket).hooks.StopStaticPods(ctx)
		cancel()
		// The context may end while the pods are listed or between two rounds.
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "the control plane's pods") {
			t.Errorf("%s: %v, want an error that names the control plane's pods", name, err)
		}
	}
}
