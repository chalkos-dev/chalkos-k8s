package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/chalkos-dev/chalkos/pkg/testwait"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	korch "github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

func pod(namespace, name, node string, owner string, mutate ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(namespace + "-" + name)},
		Spec:       corev1.PodSpec{NodeName: node},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	if owner != "" {
		controller := true
		p.OwnerReferences = []metav1.OwnerReference{{Kind: owner, Name: "owner", Controller: &controller}}
	}
	for _, m := range mutate {
		m(p)
	}
	return p
}

// drainLab is a bootstrapped control plane with a fake API server that has w1's pods. The first
// refusals evictions of a pod named guarded violate its PodDisruptionBudget.
type drainLab struct {
	s        *testNode
	cs       *fake.Clientset
	mu       sync.Mutex
	refusals int
	evicted  []string
}

func newDrainLab(t *testing.T, refusals int, nodes ...*corev1.Node) *drainLab {
	t.Helper()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	write(t, s.k.state.BootstrappedMarker(), "")
	objects := []runtime.Object{
		pod("default", "web-1", "w1", "ReplicaSet"),
		pod("default", "guarded", "w1", "StatefulSet"),
		pod("default", "bare", "w1", ""),
		pod("default", "done", "w1", "Job", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }),
		pod("kube-flannel", "flannel", "w1", "DaemonSet"),
		pod("kube-system", "static-w1", "w1", "Node", func(p *corev1.Pod) {
			p.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "x"}
		}),
		pod("default", "web-2", "w2", "ReplicaSet"),
	}
	for _, n := range nodes {
		objects = append(objects, n)
	}
	l := &drainLab{s: s, cs: fake.NewClientset(objects...), refusals: refusals}
	l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if ev.Name == "guarded" && l.refusals > 0 {
			l.refusals--
			return true, apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 0)
		}
		l.evicted = append(l.evicted, ev.Namespace+"/"+ev.Name)
		return true, l.cs.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), ev.Namespace, ev.Name)
	})
	s.k.hooks.APIClient = func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) { return l.cs, nil }
	s.k.timing.Poll = 10 * time.Millisecond
	return l
}

// onEviction answers evictions with evict, ahead of the reactors added earlier. An eviction that
// evict does not handle passes on to them.
func (l *drainLab) onEviction(evict func(ev *policyv1.Eviction) (handled bool, err error)) {
	l.cs.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		handled, err := evict(action.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction))
		return handled, nil, err
	})
}

// drain drains w1 the way the drain hook does. It waits timeout seconds for the pods; 0 means the
// default.
func (l *drainLab) drain(timeout uint32) (*korch.Drained, error) {
	return drainOf(context.Background(), l.s, drainArgs{Node: "w1", Timeout: time.Duration(timeout) * time.Second})
}

// drainOf drains the way the drain hook does and returns the hook's facts.
func drainOf(ctx context.Context, p *testNode, a drainArgs) (*korch.Drained, error) {
	d, err := p.k.drain(ctx, a)
	if err != nil {
		return nil, err
	}
	return &korch.Drained{Marked: d.marked, Evicted: d.evicted, Kept: d.kept, Unmanaged: d.unmanaged}, nil
}

func (l *drainLab) uncordon() bool {
	uncordoned, err := l.s.k.uncordon(context.Background(), "w1")
	if err != nil {
		panic(err)
	}
	return uncordoned
}

func (l *drainLab) node(t *testing.T) *corev1.Node {
	t.Helper()
	n, err := l.cs.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// patchNode sends a patch of w1 to the API server, as kubectl does.
func (l *drainLab) patchNode(t *testing.T, patchType types.PatchType, patch string) {
	t.Helper()
	if _, err := l.cs.CoreV1().Nodes().Patch(context.Background(), "w1", patchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

func (l *drainLab) pods(t *testing.T) []string {
	t.Helper()
	list, err := l.cs.CoreV1().Pods("").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list.Items {
		names = append(names, p.Namespace+"/"+p.Name)
	}
	slices.Sort(names)
	return names
}

func w1(unschedulable bool) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}, Spec: corev1.NodeSpec{Unschedulable: unschedulable}}
}

// TestDrain checks that a drain cordons and marks w1 and evicts the pods that have a controller
// other than a DaemonSet. An eviction refused by a PodDisruptionBudget is retried. A second drain
// changes nothing. Uncordoning makes the node schedulable again, once.
func TestDrain(t *testing.T) {
	l := newDrainLab(t, 2, w1(false))
	got, err := l.drain(0)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Marked || !slices.Equal(got.Evicted, []string{"default/guarded", "default/web-1"}) ||
		!slices.Equal(got.Kept, []string{"default/done", "kube-flannel/flannel", "kube-system/static-w1"}) || !slices.Equal(got.Unmanaged, []string{"default/bare"}) {
		t.Errorf("drain = %+v", got)
	}
	if n := l.node(t); !n.Spec.Unschedulable || n.Annotations[upgradeCordon] != "true" {
		t.Errorf("w1 is not cordoned and marked: %+v", n)
	}
	if want := []string{"default/bare", "default/done", "default/web-2", "kube-flannel/flannel", "kube-system/static-w1"}; !slices.Equal(l.pods(t), want) {
		t.Errorf("pods %v, want %v", l.pods(t), want)
	}
	if l.refusals != 0 {
		t.Errorf("the budget refused %d evictions less than it was asked", l.refusals)
	}
	if again, err := l.drain(0); err != nil || !again.Marked || len(again.Evicted) != 0 {
		t.Errorf("drain again = %+v, %v", again, err)
	}
	if !l.uncordon() {
		t.Error("w1 was not uncordoned")
	}
	if n := l.node(t); n.Spec.Unschedulable || n.Annotations[upgradeCordon] != "" {
		t.Errorf("w1 stays cordoned: %+v", n)
	}
	if l.uncordon() {
		t.Error("w1 was uncordoned twice")
	}
}

// TestDrainKeepsAnOperatorsCordon checks that a node an operator cordoned gets no mark and stays
// cordoned.
func TestDrainKeepsAnOperatorsCordon(t *testing.T) {
	l := newDrainLab(t, 0, w1(true))
	got, err := l.drain(0)
	if err != nil || got.Marked {
		t.Fatalf("drain = %+v, %v", got, err)
	}
	if l.uncordon() || !l.node(t).Spec.Unschedulable {
		t.Error("the upgrade uncordoned a node an operator cordoned")
	}
}

// TestDrainWaitsForTheBudget checks that a drain gives up when a PodDisruptionBudget never allows
// the eviction. The error has the pod and the reason, and the drain leaves the node cordoned.
// Another control plane would do no better, so the error is not reported as a timeout.
func TestDrainWaitsForTheBudget(t *testing.T) {
	l := newDrainLab(t, 1000, w1(false))
	_, err := l.drain(1)
	if !refused(err, ReasonDrainFailed) || !strings.Contains(err.Error(), "pods default/guarded still run") || !strings.Contains(err.Error(), "disruption budget") {
		t.Errorf("drain = %v", err)
	}
	if !l.node(t).Spec.Unschedulable {
		t.Error("w1 is not cordoned")
	}
	for _, e := range l.evicted {
		if e == "default/guarded" {
			t.Error("the guarded pod was evicted")
		}
	}
}

func TestDrainRefusals(t *testing.T) {
	l := newDrainLab(t, 0)
	if _, err := l.drain(0); !refused(err, ReasonNoNode) {
		t.Errorf("draining an unknown node: %v", err)
	}
	if _, err := drainOf(context.Background(), l.s, drainArgs{}); !refused(err, ReasonNoNode) {
		t.Errorf("draining without a node name: %v", err)
	}
	if _, err := l.s.k.uncordon(context.Background(), ""); !refused(err, ReasonNoNode) {
		t.Errorf("uncordoning without a node name: %v", err)
	}
	s := kubernetesNode(t, k8s.KindWorker, true)
	if _, err := drainOf(context.Background(), s, drainArgs{Node: "w1"}); !refused(err, ReasonNotControlPlane) {
		t.Errorf("draining through a worker: %v", err)
	}
}

// TestDrainRefused checks that a drain stops at once when the API server finally refuses evictions.
// The error has each pod and the reason, and the drain leaves the node cordoned. Another control
// plane would be refused too.
func TestDrainRefused(t *testing.T) {
	l := newDrainLab(t, 0, w1(false))
	l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
		switch ev.Name {
		case "web-1":
			return true, apierrors.NewForbidden(policyv1.Resource("evictions"), "web-1", errors.New("not allowed"))
		case "guarded":
			return true, apierrors.NewBadRequest("the eviction is malformed")
		}
		return false, nil
	})
	start := time.Now()
	_, err := l.drain(30)
	if !refused(err, ReasonDrainFailed) || !strings.Contains(err.Error(), "default/web-1: ") || !strings.Contains(err.Error(), "not allowed") ||
		!strings.Contains(err.Error(), "default/guarded: ") || !strings.Contains(err.Error(), "malformed") {
		t.Errorf("drain = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the refusal took %v", d)
	}
	if !l.node(t).Spec.Unschedulable {
		t.Error("w1 is not cordoned")
	}
}

// TestDrainErrorsLeaveOutTheCordon checks the whole error of a drain that is refused and of one
// that fails. The drain leaves the node cordoned both times, but the error does not say so, because
// a rolling reboot uncordons the node after a failed drain.
func TestDrainErrorsLeaveOutTheCordon(t *testing.T) {
	for name, test := range map[string]struct {
		eviction error
		want     string
	}{
		"refused": {
			eviction: apierrors.NewBadRequest("the eviction is malformed"),
			want:     "drain w1: evictions refused: default/web-1: the eviction is malformed",
		},
		"failed": {
			eviction: errors.New("connection refused"),
			want:     "drain w1: evict default/web-1: connection refused",
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newDrainLab(t, 0, w1(false))
			l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
				return ev.Name == "web-1", test.eviction
			})
			if _, err := l.drain(30); err == nil || err.Error() != test.want {
				t.Errorf("drain = %v, want %s", err, test.want)
			}
			if n := l.node(t); !n.Spec.Unschedulable || n.Annotations[upgradeCordon] != "true" {
				t.Errorf("w1 is not cordoned and marked: %+v", n)
			}
		})
	}
}

// TestDrainUndoneByAnOperator checks the two commands with which the docs keep a node whose removal
// failed after the drain: kubectl uncordon, and kubectl annotate to remove the drain's mark. With
// both, a rolling reboot leaves a later kubectl cordon of the operator alone. With the mark left on
// the node, the reboot takes that cordon for the drain's own and undoes it.
func TestDrainUndoneByAnOperator(t *testing.T) {
	for name, test := range map[string]struct {
		removeMark, staysCordoned bool
	}{
		"mark removed": {removeMark: true, staysCordoned: true},
		"mark left":    {removeMark: false, staysCordoned: false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newDrainLab(t, 0, w1(false))
			removing := true
			l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
				return removing && ev.Name == "web-1", apierrors.NewBadRequest("the eviction is malformed")
			})
			if _, err := l.drain(30); !refused(err, ReasonDrainFailed) {
				t.Fatalf("drain = %v", err)
			}
			removing = false
			l.patchNode(t, types.StrategicMergePatchType, `{"spec":{"unschedulable":null}}`) // kubectl uncordon w1
			if test.removeMark {
				// kubectl annotate node w1 chalkos.dev/upgrade-cordon-
				l.patchNode(t, types.MergePatchType, `{"metadata":{"annotations":{"chalkos.dev/upgrade-cordon":null}}}`)
			}
			if n := l.node(t); n.Spec.Unschedulable {
				t.Fatalf("w1 is still cordoned: %+v", n)
			}
			l.patchNode(t, types.StrategicMergePatchType, `{"spec":{"unschedulable":true}}`) // kubectl cordon w1

			// The drain and the uncordon of a rolling reboot.
			if _, err := l.drain(0); err != nil {
				t.Fatal(err)
			}
			l.uncordon()
			if n := l.node(t); n.Spec.Unschedulable != test.staysCordoned {
				t.Errorf("after the reboot, w1 is cordoned: %v, want %v", n.Spec.Unschedulable, test.staysCordoned)
			}
		})
	}
}

// TestDrainRetriesServerErrors checks that an eviction is retried after an API server error, which
// may be temporary.
func TestDrainRetriesServerErrors(t *testing.T) {
	l := newDrainLab(t, 0, w1(false))
	failures := 1
	l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
		if ev.Name != "web-1" || failures == 0 {
			return false, nil
		}
		failures--
		return true, apierrors.NewServiceUnavailable("the API server is busy")
	})
	got, err := l.drain(30)
	if err != nil || !slices.Equal(got.Evicted, []string{"default/guarded", "default/web-1"}) || !slices.Contains(l.evicted, "default/web-1") {
		t.Errorf("drain = %+v, %v; evicted %v", got, err, l.evicted)
	}
}

// TestDrainServerErrorsTimeOut checks that a drain gives up at its timeout when the API server
// keeps failing an eviction, as it does for a pod with several PodDisruptionBudgets. The error has
// the pod and the reason.
func TestDrainServerErrorsTimeOut(t *testing.T) {
	l := newDrainLab(t, 0, w1(false))
	l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
		return ev.Name == "guarded", apierrors.NewInternalError(errors.New("This pod has more than one PodDisruptionBudget, which the eviction subresource does not support."))
	})
	_, err := l.drain(1)
	if !refused(err, ReasonDrainFailed) || !strings.Contains(err.Error(), "pods default/guarded still run") || !strings.Contains(err.Error(), "more than one PodDisruptionBudget") {
		t.Errorf("drain = %v", err)
	}
}

// TestDrainTimesOut gives up on pods that were evicted but never stopped: the one case of a
// timeout.
func TestDrainTimesOut(t *testing.T) {
	l := newDrainLab(t, 0, w1(false))
	// Accepted, but the pod keeps running.
	l.onEviction(func(*policyv1.Eviction) (bool, error) { return true, nil })
	_, err := l.drain(1)
	if !refused(err, ReasonDrainFailed) || !strings.Contains(err.Error(), "pods default/guarded, default/web-1 still run: they did not stop") {
		t.Errorf("drain = %v", err)
	}
}

// TestDrainCordonsAMarkedNode checks that a marked node that was made schedulable by hand is
// cordoned again before anything is evicted.
func TestDrainCordonsAMarkedNode(t *testing.T) {
	marked := w1(false)
	marked.Annotations = map[string]string{upgradeCordon: "true"}
	l := newDrainLab(t, 0, marked)
	l.onEviction(func(*policyv1.Eviction) (bool, error) {
		// Go through the tracker: the clientset is locked while its reactors run.
		n, err := l.cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("nodes"), "", "w1")
		if err != nil || !n.(*corev1.Node).Spec.Unschedulable {
			t.Errorf("a pod was evicted from a schedulable node: %v", err)
		}
		return false, nil
	})
	got, err := l.drain(0)
	if err != nil || !got.Marked {
		t.Fatalf("drain = %+v, %v", got, err)
	}
	if n := l.node(t); !n.Spec.Unschedulable || n.Annotations[upgradeCordon] != "true" {
		t.Errorf("w1 is not cordoned and marked: %+v", n)
	}
}

// TestDrainEmptyDir checks that pods with emptyDir volumes are evicted only when their data may be
// lost. Otherwise the drain lists them and evicts nothing.
func TestDrainEmptyDir(t *testing.T) {
	cache := pod("default", "cache", "w1", "ReplicaSet", func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	})
	l := newDrainLab(t, 0, w1(false))
	if err := l.cs.Tracker().Add(cache); err != nil {
		t.Fatal(err)
	}
	_, err := l.drain(0)
	if !refused(err, ReasonEmptyDirVolumes) || !strings.Contains(err.Error(), "default/cache") || !strings.Contains(err.Error(), "--set k8s.deleteEmptyDir=true") {
		t.Errorf("drain = %v", err)
	}
	if len(l.evicted) != 0 || !l.node(t).Spec.Unschedulable {
		t.Errorf("evicted %v, cordoned %v", l.evicted, l.node(t).Spec.Unschedulable)
	}
	resp, err := drainOf(context.Background(), l.s, drainArgs{Node: "w1", DeleteEmptyDir: true})
	if err != nil || !slices.Contains(resp.Evicted, "default/cache") {
		t.Errorf("drain deleting emptyDir data = %v, %v", resp, err)
	}
}

// TestDrainWaitsForStoppingPods checks that a drain finishes only once the node's pods have
// stopped. A second drain after a timeout waits for the pods the first one evicted without evicting
// them again, as for any pod that is already terminating.
func TestDrainWaitsForStoppingPods(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		podsResource := corev1.SchemeGroupVersion.WithResource("pods")
		l := newDrainLab(t, 0, w1(false))
		leaving := pod("kube-flannel", "leaving", "w1", "DaemonSet", func(p *corev1.Pod) {
			now := metav1.Now()
			p.DeletionTimestamp = &now
		})
		if err := l.cs.Tracker().Add(leaving); err != nil {
			t.Fatal(err)
		}
		// The eviction is accepted, but the pod takes a while to stop.
		l.onEviction(func(ev *policyv1.Eviction) (bool, error) {
			l.mu.Lock()
			l.evicted = append(l.evicted, ev.Namespace+"/"+ev.Name)
			l.mu.Unlock()
			obj, err := l.cs.Tracker().Get(podsResource, ev.Namespace, ev.Name)
			if err != nil {
				return true, err
			}
			p := obj.(*corev1.Pod).DeepCopy()
			now := metav1.Now()
			p.DeletionTimestamp = &now
			return true, l.cs.Tracker().Update(podsResource, p, ev.Namespace)
		})
		stopping := "pods default/guarded, default/web-1, kube-flannel/leaving still run"
		for i := range 2 {
			if _, err := l.drain(1); !refused(err, ReasonDrainFailed) || !strings.Contains(err.Error(), stopping) {
				t.Fatalf("drain %d = %v", i, err)
			}
		}
		if want := []string{"default/guarded", "default/web-1"}; !slices.Equal(slices.Sorted(slices.Values(l.evicted)), want) {
			t.Errorf("evicted %v, want each of %v once", l.evicted, want)
		}
		go func() {
			time.Sleep(300 * time.Millisecond)
			for _, p := range []string{"default/guarded", "default/web-1", "kube-flannel/leaving"} {
				ns, name, _ := strings.Cut(p, "/")
				if err := l.cs.Tracker().Delete(podsResource, ns, name); err != nil {
					t.Error(err)
				}
			}
		}()
		start := time.Now()
		if _, err := l.drain(10); err != nil {
			t.Fatalf("drain once the pods stopped = %v", err)
		}
		if d := time.Since(start); d < 300*time.Millisecond {
			t.Errorf("the drain finished after %v, before the pods stopped", d)
		}
	})
}
