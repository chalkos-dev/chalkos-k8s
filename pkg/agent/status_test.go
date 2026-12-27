package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

func TestServesFile(t *testing.T) {
	served, _ := pki.SelfSigned("served", time.Now())
	other, _ := pki.SelfSigned("other", time.Now())
	pair, _ := tls.X509KeyPair([]byte(served.Certificate), []byte(served.Key))
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "served.crt"), served.Certificate)
	write(t, filepath.Join(dir, "other.crt"), other.Certificate)
	if err := servesFile(context.Background(), addr, filepath.Join(dir, "served.crt")); err != nil {
		t.Error(err)
	}
	if err := servesFile(context.Background(), addr, filepath.Join(dir, "other.crt")); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Errorf("another certificate: %v", err)
	}
	if err := servesFile(context.Background(), "127.0.0.1:1", filepath.Join(dir, "served.crt")); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("nothing listening: %v", err)
	}
}

// withKubelet sets the version of the image's kubelet in the node's cluster file, so a test can
// tell it from the API server's 1.37.1.
func withKubelet(t *testing.T, p *testNode, version string) {
	t.Helper()
	c, err := k8s.ReadCluster(p.k.state.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	c.Version = version
	write(t, p.k.state.Cluster, kubetest.JSON(t, c))
}

// TestStatusReportsTheVersions checks that every node reports its config's API server and its
// image's kubelet, even while it prepares. Only a bootstrapped control plane reports its static
// pods.
func TestStatusReportsTheVersions(t *testing.T) {
	for name, tc := range map[string]struct {
		kind  string
		share bool
	}{
		"preparing worker":        {k8s.KindWorker, false},
		"joined worker":           {k8s.KindWorker, true},
		"preparing control plane": {k8s.KindControlPlane, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := kubernetesNode(t, tc.kind, tc.share)
			withKubelet(t, s, "1.36.4")
			st := s.Status(t)
			if st.APIServerVersion != "1.37.1" || st.KubeletVersion != "1.36.4" {
				t.Errorf("API server %q, kubelet %q; want 1.37.1 and 1.36.4", st.APIServerVersion, st.KubeletVersion)
			}
			if st.ControlPlanePods != "" || st.ControlPlanePodsCurrent || len(st.ControlPlaneStaticPods) != 0 {
				t.Errorf("control-plane pods %q, %v; want none", st.ControlPlanePods, st.ControlPlanePodsCurrent)
			}
		})
	}
}

// TestStatusReportsTheStaticPods checks what a bootstrapped control plane reads from its own API
// server: whether it runs on its current certificates, and whether its static pods run its config's
// images.
func TestStatusReportsTheStaticPods(t *testing.T) {
	images := k8s.Images{
		KubeAPIServer:         "registry.k8s.io/kube-apiserver:v1.37.1",
		KubeControllerManager: "registry.k8s.io/kube-controller-manager:v1.37.1",
		KubeScheduler:         "registry.k8s.io/kube-scheduler:v1.37.1",
	}
	for name, tc := range map[string]struct {
		client  func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error)
		want    string
		current bool
		pods    int
	}{
		"current": {func(c k8s.Cluster, _ kpki.Secrets) (kubernetes.Interface, error) {
			return fake.NewClientset(
				mirrorPod("kube-apiserver", "n1", images.KubeAPIServer, true),
				mirrorPod("kube-controller-manager", "n1", images.KubeControllerManager, true),
				mirrorPod("kube-scheduler", "n1", images.KubeScheduler, true),
				mirrorPod("etcd", "n1", c.Images.Etcd, true),
			), nil
		}, "current", true, 4},
		"no client": {func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) {
			return nil, errors.New("no share")
		}, "its static pods are unknown: no share", false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := kubernetesNode(t, k8s.KindControlPlane, true)
			if err := s.k.state.MarkBootstrapped(time.Now()); err != nil {
				t.Fatal(err)
			}
			s.k.hooks.Node = func(context.Context) (*corev1.Node, error) {
				n := kubernetestest.ReadyNode()
				n.Name = "n1"
				return n, nil
			}
			s.k.hooks.CheckControlPlane = func(context.Context, k8s.Cluster, kpki.Secrets) error { return nil }
			s.k.hooks.APIClient = tc.client
			st := s.Status(t)
			if st.ControlPlane != "current" {
				t.Errorf("control plane %q", st.ControlPlane)
			}
			if st.ControlPlanePods != tc.want || st.ControlPlanePodsCurrent != tc.current {
				t.Errorf("control-plane pods %q, %v; want %q, %v", st.ControlPlanePods, st.ControlPlanePodsCurrent, tc.want, tc.current)
			}
			if len(st.ControlPlaneStaticPods) != tc.pods {
				t.Errorf("static pods %v, want %d", st.ControlPlaneStaticPods, tc.pods)
			}
			for _, p := range st.ControlPlaneStaticPods {
				if !p.Ready || p.Message != "" {
					t.Errorf("static pod %v, want Ready and current", p)
				}
			}
			if st.APIServerVersion != "1.37.1" || st.KubeletVersion != "1.37.1" {
				t.Errorf("API server %q, kubelet %q", st.APIServerVersion, st.KubeletVersion)
			}
		})
	}
}

// TestStatusReportsWhyTheNodeIsNotReady checks that the status has the reason and the message of
// the Node's Ready condition. The values are those the kubelet reports on a cluster without a CNI.
func TestStatusReportsWhyTheNodeIsNotReady(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	const message = "container runtime network not ready: NetworkReady=false reason:NetworkPluginNotReady message:Network plugin returns error: cni plugin not initialized"
	s.k.hooks.Node = func(context.Context) (*corev1.Node, error) {
		n := kubernetestest.ReadyNode()
		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse, Reason: "KubeletNotReady", Message: message}}
		return n, nil
	}
	st := s.Status(t)
	if st.NodeReady != "False" || st.NodeReadyReason != "KubeletNotReady" || st.NodeReadyMessage != message {
		t.Errorf("node ready %q, reason %q, message %q", st.NodeReady, st.NodeReadyReason, st.NodeReadyMessage)
	}
}

// TestStatusIgnoresTheNodeOfThePreviousBoot checks that a Ready condition counts only if the
// kubelet reported it in the running boot.
func TestStatusIgnoresTheNodeOfThePreviousBoot(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	node := kubernetestest.ReadyNode()
	s.k.hooks.Node = func(context.Context) (*corev1.Node, error) { return node, nil }
	const notReported = "unknown: the kubelet has not reported since the node booted"
	for bootID, want := range map[string]string{
		kubernetestest.BootID:                  "True",
		"0b7f2b1c-93a4-4a0e-8f0b-3c1a5d0e7e42": notReported,
		"":                                     notReported,
	} {
		node.Status.NodeInfo.BootID = bootID
		if st := s.Status(t); st.NodeReady != want {
			t.Errorf("with the Node's boot ID %q: node ready %q, want %q", bootID, st.NodeReady, want)
		}
	}
	if err := os.Remove(s.k.o.BootIDFile); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(t); !strings.HasPrefix(st.NodeReady, "unknown: read the boot's ID: ") {
		t.Errorf("without the running boot's ID: node ready %q", st.NodeReady)
	}
}

// TestFactsReportTheUpgradeCordon checks that the facts have the cordon of a run, but not one an
// operator set, and not one that kubectl uncordon ended, which keeps the run's mark.
func TestFactsReportTheUpgradeCordon(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	node := kubernetestest.ReadyNode()
	s.k.hooks.Node = func(context.Context) (*corev1.Node, error) { return node, nil }
	for name, test := range map[string]struct{ marked, unschedulable, want bool }{
		"schedulable":             {},
		"cordoned by an operator": {unschedulable: true},
		"cordoned by a run":       {marked: true, unschedulable: true, want: true},
		"uncordoned with kubectl": {marked: true},
	} {
		node.Spec.Unschedulable, node.Annotations = test.unschedulable, nil
		if test.marked {
			node.Annotations = map[string]string{upgradeCordon: "true"}
		}
		if f, err := (&Agent{k: s.k}).Facts(t.Context()); err != nil || f.UpgradeCordoned != test.want {
			t.Errorf("%s: upgradeCordoned %v, want %v, error %v", name, f.UpgradeCordoned, test.want, err)
		}
	}
}

// TestStatusReportsPodsNotRunning checks which of the node's pods are listed as not running, with
// pending ones first. These are pods that neither run nor succeeded, except a Job's failed ones,
// and running pods with a waiting container. They are read with the kubelet's credentials.
func TestStatusReportsPodsNotRunning(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	waiting := func(reason string) []corev1.ContainerStatus {
		return []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}}
	}
	s.k.hooks.Node = func(context.Context) (*corev1.Node, error) {
		n := kubernetestest.ReadyNode()
		n.Name = "n1"
		return n, nil
	}
	job := []metav1.OwnerReference{{Kind: "Job", Name: "backup"}}
	s.k.hooks.Pods = func(_ context.Context, node string) ([]corev1.Pod, error) {
		if node != "n1" {
			t.Errorf("pods of %q", node)
		}
		return []corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "ok"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "done"}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "web", Name: "crash"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: waiting("CrashLoopBackOff")}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "pull"}, Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: waiting("ImagePullBackOff")}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "evicted"}, Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "backup-1", OwnerReferences: job}, Status: corev1.PodStatus{Phase: corev1.PodFailed}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "web", Name: "init"}, Status: corev1.PodStatus{
				Phase:                 corev1.PodPending,
				InitContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}}},
				ContainerStatuses:     waiting("PodInitializing"),
			}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "web", Name: "sidecar"}, Status: corev1.PodStatus{
				Phase:                 corev1.PodRunning,
				InitContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}},
			}},
		}, nil
	}
	st := s.Status(t)
	var got []string
	for _, p := range st.PodsNotRunning {
		got = append(got, p.Namespace+"/"+p.Name+" "+p.Phase+" "+p.Reason)
	}
	want := []string{
		"apps/pull Pending ImagePullBackOff", "web/init Pending Init:Error",
		"web/crash Running CrashLoopBackOff", "web/sidecar Running Init:CrashLoopBackOff",
		"apps/evicted Failed Evicted",
	}
	if !slices.Equal(got, want) || st.PodsNotRunningTotal != 5 || st.PodsError != "" {
		t.Errorf("pods not running %q of %d, error %q; want %q", got, st.PodsNotRunningTotal, st.PodsError, want)
	}

	s.k.hooks.Pods = func(context.Context, string) ([]corev1.Pod, error) { return nil, errors.New("forbidden") }
	if st := s.Status(t); st.PodsError != "forbidden" || len(st.PodsNotRunning) != 0 {
		t.Errorf("pods error %q, pods %v", st.PodsError, st.PodsNotRunning)
	}
}

// TestStatusReportsReadyDaemonSets checks that a DaemonSet is listed only if its pod on the node is
// Ready and stays, and if all containers in the pod's status run since the boot.
func TestStatusReportsReadyDaemonSets(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	s.k.hooks.Pods = func(context.Context, string) ([]corev1.Pod, error) {
		pod := func(kind, name string, ready corev1.ConditionStatus, containers ...string) corev1.Pod {
			var statuses []corev1.ContainerStatus
			for _, id := range containers {
				statuses = append(statuses, corev1.ContainerStatus{ContainerID: id})
			}
			return corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", OwnerReferences: []metav1.OwnerReference{{Kind: kind, Name: name, Controller: new(true)}}},
				Status: corev1.PodStatus{
					Phase:             corev1.PodRunning,
					Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}},
					ContainerStatuses: statuses,
				},
			}
		}
		leaving := pod("DaemonSet", "leaving", corev1.ConditionTrue, "containerd://running")
		leaving.DeletionTimestamp = new(metav1.Now())
		return []corev1.Pod{
			pod("DaemonSet", "cilium", corev1.ConditionTrue, "containerd://running", "containerd://sidecar"),
			pod("DaemonSet", "starting", corev1.ConditionFalse, "containerd://running"),
			pod("ReplicaSet", "web", corev1.ConditionTrue, "containerd://running"), leaving,
			pod("DaemonSet", "before-the-boot", corev1.ConditionTrue, "containerd://gone"),
			pod("DaemonSet", "partly-restarted", corev1.ConditionTrue, "containerd://running", "containerd://gone"),
			pod("DaemonSet", "without-an-id", corev1.ConditionTrue, "containerd://"),
			pod("DaemonSet", "without-containers", corev1.ConditionTrue),
		}, nil
	}
	for _, id := range []string{"running", "sidecar"} {
		if err := os.MkdirAll(filepath.Join(s.k.o.TasksDir, id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.Status(t); !slices.Equal(st.ReadyDaemonSets, []string{"kube-system/cilium"}) {
		t.Errorf("ready DaemonSets %q", st.ReadyDaemonSets)
	}
}

// TestStatusListsTwentyPodsNotRunning checks that the status lists the first 20 pods that do not
// run, but counts all of them.
func TestStatusListsTwentyPodsNotRunning(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	s.k.hooks.Pods = func(context.Context, string) ([]corev1.Pod, error) {
		var pods []corev1.Pod
		for i := range 25 {
			pods = append(pods, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "web", Name: fmt.Sprintf("pod-%02d", i)}, Status: corev1.PodStatus{Phase: corev1.PodPending}})
		}
		return pods, nil
	}
	st := s.Status(t)
	if len(st.PodsNotRunning) != 20 || st.PodsNotRunningTotal != 25 || st.PodsNotRunning[19].Name != "pod-19" {
		t.Errorf("%d pods listed of %d", len(st.PodsNotRunning), st.PodsNotRunningTotal)
	}
}

// TestStatusWithoutACluster checks that a node whose config has no cluster for its image reports
// this as a state. A request that needs the cluster fails with an error that says so.
func TestStatusWithoutACluster(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	if err := os.Remove(s.k.state.Cluster); err != nil {
		t.Fatal(err)
	}
	st := s.Status(t)
	if st.Phase != PhaseNoCluster || st.State != "no cluster: the node's config gives none for this image" {
		t.Errorf("status = %v", st)
	}
	if _, err := s.k.controlPlane(); err == nil || err.Error() != "the node's config gives no Kubernetes cluster for this image" {
		t.Errorf("controlPlane = %v", err)
	}
}
