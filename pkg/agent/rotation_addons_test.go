package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
)

// TestRestartAddons checks that the workloads chalkd applied restart once kube-root-ca.crt has
// every Kubernetes CA, and that the step waits for their rollouts. This includes workloads from
// another control plane's Addon documents, which are not among the node's own objects. Workloads
// that another manager applied are not restarted.
func TestRestartAddons(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := kubernetesNode(t, k8s.KindControlPlane, true)
		write(t, s.k.state.BootstrappedMarker(), "")
		share, err := s.k.state.ReadSecrets()
		if err != nil {
			t.Fatal(err)
		}
		two := int32(2)
		other := secretsCA(t)
		meta := func(namespace, name, manager string) metav1.ObjectMeta {
			return metav1.ObjectMeta{Namespace: namespace, Name: name,
				// The fake API drops an incomplete entry when the object is patched.
				ManagedFields: []metav1.ManagedFieldsEntry{{Manager: manager, Operation: metav1.ManagedFieldsOperationApply, APIVersion: "apps/v1",
					FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:replicas":{}}}`)}}}}
		}
		client := withAPI(s,
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-flannel", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": other}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
			&appsv1.Deployment{ObjectMeta: meta("kube-system", "coredns", kapply.FieldManager), Spec: appsv1.DeploymentSpec{Replicas: &two},
				Status: appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}},
			&appsv1.DaemonSet{ObjectMeta: meta("kube-flannel", "kube-flannel-ds", kapply.FieldManager),
				Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, UpdatedNumberScheduled: 1, NumberAvailable: 2}},
			// From an Addon document of another control plane, which this node does not have.
			&appsv1.Deployment{ObjectMeta: meta("monitoring", "exporter", kapply.FieldManager),
				Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}},
			// The user's own workload, applied with kubectl.
			&appsv1.Deployment{ObjectMeta: meta("default", "web", "kubectl"),
				Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}},
		)
		ctx := context.Background()

		// kube-root-ca.crt in kube-flannel has another CA, so nothing restarts.
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if _, err := agentOf(s).RestartAddons(short); err == nil || !strings.Contains(err.Error(), "kube-root-ca.crt of kube-flannel") {
			t.Fatalf("err = %v, want a wait for kube-flannel's kube-root-ca.crt", err)
		}
		if d, _ := client.AppsV1().Deployments("kube-system").Get(ctx, "coredns", metav1.GetOptions{}); d.Spec.Template.Annotations[restartedAnnotation] != "" {
			t.Error("coredns restarted before every namespace trusted the CAs")
		}

		// Once it has the CAs, the workloads restart, and the step waits for flannel's rollout.
		cm, _ := client.CoreV1().ConfigMaps("kube-flannel").Get(ctx, "kube-root-ca.crt", metav1.GetOptions{})
		cm.Data["ca.crt"] = share.CABundle()
		if _, err := client.CoreV1().ConfigMaps("kube-flannel").Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		// Return an incomplete status on the first observation after the patch.
		observations := 0
		client.PrependReactor("get", "daemonsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			handled, obj, err := k8stesting.ObjectReaction(client.Tracker())(action)
			if err != nil {
				return handled, obj, err
			}
			ds := obj.(*appsv1.DaemonSet)
			if ds.Spec.Template.Annotations[restartedAnnotation] != "" {
				observations++
				if observations > 1 {
					ds.Status.UpdatedNumberScheduled = 2
				}
			}
			return handled, ds, nil
		})
		addons := []string{"kube-system/Deployment/coredns", "monitoring/Deployment/exporter", "kube-flannel/DaemonSet/kube-flannel-ds"}
		if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || !slices.Equal(left, addons) {
			t.Errorf("to restart: %v, %v, want %v", left, err, addons)
		}
		resp, err := agentOf(s).RestartAddons(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || len(left) != 0 {
			t.Errorf("to restart after the restart: %v, %v", left, err)
		}
		// The accept of a rotation adds a CA.
		if left, err := notRestarted(ctx, client.AppsV1(), share.CABundle()+other); err != nil || !slices.Equal(left, addons) {
			t.Errorf("to restart with another CA: %v, %v, want %v", left, err, addons)
		}
		if !slices.Equal(resp.Restarted, addons) {
			t.Errorf("restarted %v, want %v", resp.Restarted, addons)
		}
		if d, _ := client.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{}); d.Spec.Template.Annotations[restartedAnnotation] != "" {
			t.Error("the cluster's own workload restarted")
		}
		if observations < 2 {
			t.Fatal("the step ended before flannel rolled out")
		}
		d, _ := client.AppsV1().Deployments("kube-system").Get(ctx, "coredns", metav1.GetOptions{})
		ds, _ := client.AppsV1().DaemonSets("kube-flannel").Get(ctx, "kube-flannel-ds", metav1.GetOptions{})
		if d.Spec.Template.Annotations[restartedAnnotation] == "" || ds.Spec.Template.Annotations[restartedAnnotation] == "" {
			t.Error("a workload's pod template was not changed")
		}
	})
}

// TestNotRestartedInTheSwitch checks that a workload restarted in the accept of a rotation still has
// to restart in the switch. Both phases trust the same two CAs, but another one issues.
func TestNotRestartedInTheSwitch(t *testing.T) {
	old, next := secretsCA(t), secretsCA(t)
	accept, err := rootCAsDigest(old + next)
	if err != nil {
		t.Fatal(err)
	}
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "coredns",
		ManagedFields: []metav1.ManagedFieldsEntry{{Manager: kapply.FieldManager, Operation: metav1.ManagedFieldsOperationApply}}}}
	d.Spec.Template.Annotations = map[string]string{rootCAsAnnotation: accept}
	apps := fake.NewClientset(d).AppsV1()
	for _, tc := range []struct {
		phase, bundle string
		want          []string
	}{
		{"accept", old + next, nil},
		{"switch", next + old, []string{"kube-system/Deployment/coredns"}},
	} {
		if left, err := notRestarted(context.Background(), apps, tc.bundle); err != nil || !slices.Equal(left, tc.want) {
			t.Errorf("to restart in the %s: %v, %v, want %v", tc.phase, left, err, tc.want)
		}
	}
}

// secretsCA returns the certificate of a CA from other secrets.
func secretsCA(t *testing.T) string {
	t.Helper()
	share := agenttest.Secrets(t, k8s.KindControlPlane, "n1")
	return share.CA.Certificate
}

// TestRestartAddonsListsAfterTheWait checks that a workload chalkd applies while the step waits for
// kube-root-ca.crt is restarted too. A workload that another manager replaced after the last list
// is not restarted.
func TestRestartAddonsListsAfterTheWait(t *testing.T) {
	s, _, _ := memberNode(t)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	meta := func(namespace, name, manager string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: namespace, Name: name,
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: manager, Operation: metav1.ManagedFieldsOperationApply}}}
	}
	ready := appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
	client := withAPI(s,
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "late", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
		&appsv1.Deployment{ObjectMeta: meta("kube-system", "coredns", kapply.FieldManager), Status: ready},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "z-last", Name: rootCAConfigMap}, Data: map[string]string{"ca.crt": share.CABundle()}},
		&appsv1.Deployment{ObjectMeta: meta("z-last", "replaced", kapply.FieldManager), Status: ready},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lists := 0
	client.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		handled, list, err := k8stesting.ObjectReaction(client.Tracker())(action)
		lists++
		switch lists {
		case 1:
			// Applied during the wait, in a namespace that has not been waited for yet.
			d := &appsv1.Deployment{ObjectMeta: meta("late", "addon", kapply.FieldManager), Status: ready}
			if err := client.Tracker().Add(d); err != nil {
				t.Error(err)
			}
		case 3:
			// Replaced after the last list by a workload of another manager.
			d := &appsv1.Deployment{ObjectMeta: meta("z-last", "replaced", "kubectl"), Status: ready}
			if err := client.Tracker().Delete(appsv1.SchemeGroupVersion.WithResource("deployments"), "z-last", "replaced"); err != nil {
				t.Error(err)
			}
			if err := client.Tracker().Add(d); err != nil {
				t.Error(err)
			}
		}
		return handled, list, err
	})
	resp, err := agentOf(s).RestartAddons(ctx)
	if err == nil || !strings.Contains(err.Error(), "z-last/Deployment/replaced") {
		t.Fatalf("expected ownership change error, got %v", err)
	}
	if want := []string{"kube-system/Deployment/coredns", "late/Deployment/addon"}; !slices.Equal(resp.Restarted, want) {
		t.Errorf("restarted %v, want %v", resp.Restarted, want)
	}
	if d, _ := client.AppsV1().Deployments("z-last").Get(ctx, "replaced", metav1.GetOptions{}); d.Spec.Template.Annotations[restartedAnnotation] != "" {
		t.Error("the replacement chalkd did not apply restarted")
	}
}

// TestRestartAddonsDoesNotWaitForWhatNeverRollsOut checks workloads whose pods a restart does not
// replace. They are restarted and reported, but not waited for.
func TestRestartAddonsDoesNotWaitForWhatNeverRollsOut(t *testing.T) {
	s, _, _ := memberNode(t)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	one, two := int32(1), int32(2)
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "apps", Name: name,
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: kapply.FieldManager, Operation: metav1.ManagedFieldsOperationApply}}}
	}
	withAPI(s,
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
		&appsv1.DaemonSet{ObjectMeta: meta("on-delete"),
			Spec:   appsv1.DaemonSetSpec{UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}},
			Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, NumberAvailable: 2}},
		&appsv1.StatefulSet{ObjectMeta: meta("on-delete"),
			Spec:   appsv1.StatefulSetSpec{Replicas: &two, UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}},
			Status: appsv1.StatefulSetStatus{ReadyReplicas: 2}},
		&appsv1.StatefulSet{ObjectMeta: meta("partitioned"),
			Spec: appsv1.StatefulSetSpec{Replicas: &two, UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType,
				RollingUpdate: &appsv1.RollingUpdateStatefulSetStrategy{Partition: &one}}},
			Status: appsv1.StatefulSetStatus{ReadyReplicas: 2}},
		&appsv1.Deployment{ObjectMeta: meta("paused"), Spec: appsv1.DeploymentSpec{Replicas: &two, Paused: true},
			Status: appsv1.DeploymentStatus{Replicas: 2, AvailableReplicas: 2}},
		&appsv1.Deployment{ObjectMeta: meta("rolls"), Spec: appsv1.DeploymentSpec{Replicas: &two},
			Status: appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := agentOf(s).RestartAddons(ctx)
	if err != nil {
		t.Fatalf("the step waited for workloads that never roll out on a restart: %v", err)
	}
	if len(resp.Restarted) != 5 {
		t.Errorf("restarted %v, want every workload", resp.Restarted)
	}
	want := []string{"apps/Deployment/paused", "apps/DaemonSet/on-delete", "apps/StatefulSet/on-delete", "apps/StatefulSet/partitioned"}
	if !slices.Equal(resp.NotWaited, want) {
		t.Errorf("not waited for %v, want %v", resp.NotWaited, want)
	}
}

func TestAddonDisappears(t *testing.T) {
	for _, phase := range []string{"during discovery", "before patch", "after patch", "replaced"} {
		t.Run(phase, func(t *testing.T) {
			bundle := secretsCA(t)
			client := fake.NewClientset(
				&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: rootCAConfigMap}, Data: map[string]string{"ca.crt": bundle}},
				&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "app", UID: "original", ManagedFields: []metav1.ManagedFieldsEntry{{Manager: kapply.FieldManager, Operation: metav1.ManagedFieldsOperationApply}}}},
			)
			if phase == "during discovery" {
				client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
					if err := client.Tracker().Delete(appsv1.SchemeGroupVersion.WithResource("deployments"), "ns", "app"); err != nil {
						t.Fatal(err)
					}
					return false, nil, nil
				})
			}
			client.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if phase == "before patch" {
					if err := client.Tracker().Delete(action.GetResource(), "ns", "app"); err != nil {
						t.Fatal(err)
					}
					return false, nil, nil
				}
				handled, patched, err := k8stesting.ObjectReaction(client.Tracker())(action)
				if err != nil {
					return handled, patched, err
				}
				if err := client.Tracker().Delete(action.GetResource(), "ns", "app"); err != nil {
					t.Fatal(err)
				}
				if phase == "replaced" {
					d := patched.(*appsv1.Deployment).DeepCopy()
					d.UID = "new"
					d.Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
					if err := client.Tracker().Add(d); err != nil {
						t.Fatal(err)
					}
				}
				return handled, patched, nil
			})
			rollout := addonRollout{apps: client.AppsV1(), configMaps: client.CoreV1(), interval: time.Millisecond, now: time.Now}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			restarted, skipped, err := rollout.restart(ctx, bundle)
			var want []string
			if phase == "after patch" || phase == "replaced" {
				want = []string{"ns/Deployment/app"}
			}
			if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "ns/Deployment/app") || !slices.Equal(restarted, want) || len(skipped) != 0 {
				t.Fatalf("restarted %v, skipped %v, error %v", restarted, skipped, err)
			}
		})
	}
}
