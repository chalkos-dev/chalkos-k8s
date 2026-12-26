package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
			rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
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

var (
	deploymentsResource = appsv1.SchemeGroupVersion.WithResource("deployments")
	replicaSetsResource = appsv1.SchemeGroupVersion.WithResource("replicasets")
	podsResource        = corev1.SchemeGroupVersion.WithResource("pods")
	configMapsResource  = corev1.SchemeGroupVersion.WithResource("configmaps")
)

func controlledBy(kind, name string, uid types.UID) []metav1.OwnerReference {
	yes := true
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, UID: uid, Controller: &yes}}
}

// addonDeployment returns a Deployment that chalkd applied. Its status says that its one pod runs
// the current template.
func addonDeployment(name string, uid types.UID) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: name, UID: uid,
		// The fake API drops an incomplete entry when the object is patched.
		ManagedFields: []metav1.ManagedFieldsEntry{{Manager: kapply.FieldManager, Operation: metav1.ManagedFieldsOperationApply, APIVersion: "apps/v1",
			FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:replicas":{}}}`)}}}},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}}
}

func replicaSet(name string, uid types.UID, owner []metav1.OwnerReference) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: name, UID: uid, OwnerReferences: owner}}
}

// podOf returns a pod that runs on a node.
func podOf(name string, uid types.UID, owner []metav1.OwnerReference) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: name, UID: uid, OwnerReferences: owner, CreationTimestamp: metav1.Now()},
		Spec: corev1.PodSpec{NodeName: "n1"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

func rootCAs(bundle string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: rootCAConfigMap}, Data: map[string]string{"ca.crt": bundle}}
}

// TestRestartAddonsAfterADeletedController checks the retries of a restart in which an add-on's
// controller was deleted and left its pod running. They fail, name the pod and change nothing, and
// the gate does not pass, until the pod is gone. The pod started just now, so its age does not tell
// that it has the old CAs or token.
func TestRestartAddonsAfterADeletedController(t *testing.T) {
	const oldPod = "kube-system/Pod/coredns-1-a"
	for _, tc := range []struct {
		name string
		// during deletes the controller in the wait for kube-root-ca.crt, not after the patch.
		// replaced applies another one under its name, which does not adopt the pod.
		// serviceAccount restarts an add-on that already restarted with the current CAs.
		during, replaced, serviceAccount bool
		// gate is what AddonsToRestart lists while the old pod runs.
		gate []string
	}{
		{name: "after the patch", gate: []string{oldPod}},
		{name: "after the patch, for the service-account key", serviceAccount: true, gate: []string{oldPod}},
		{name: "during the wait for the CAs", during: true,
			gate: []string{"kube-system/Deployment/metrics", oldPod, "kube-system/Pod/metrics-1-0"}},
		{name: "replaced under its name", replaced: true, gate: []string{"kube-system/Deployment/coredns", oldPod}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := memberNode(t)
			share, err := s.k.state.ReadSecrets()
			if err != nil {
				t.Fatal(err)
			}
			coredns := addonDeployment("coredns", "d1")
			old := podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1"))
			if tc.serviceAccount {
				digest, err := rootCAsDigest(share.CABundle())
				if err != nil {
					t.Fatal(err)
				}
				coredns.Spec.Template.Annotations = map[string]string{rootCAsAnnotation: digest, restartedAnnotation: "2026-12-09T10:14:02Z"}
				old.Annotations = map[string]string{rootCAsAnnotation: digest, restartedAnnotation: "2026-12-09T10:14:02Z"}
			}
			metricsPod := func(restarts int) *corev1.Pod {
				name := fmt.Sprintf("metrics-1-%d", restarts)
				return podOf(name, types.UID(name), controlledBy("ReplicaSet", "metrics-1", "rs2"))
			}
			client := withAPI(s, rootCAs(share.CABundle()),
				coredns, replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), old,
				addonDeployment("metrics", "m1"), replicaSet("metrics-1", "rs2", controlledBy("Deployment", "metrics", "m1")), metricsPod(0))
			deleted := false
			deleteController := func() {
				if deleted {
					return
				}
				deleted = true
				if err := client.Tracker().Delete(deploymentsResource, "kube-system", "coredns"); err != nil {
					t.Error(err)
				}
				// The garbage collector orphans the ReplicaSet, which keeps its pod.
				if err := client.Tracker().Update(replicaSetsResource, replicaSet("coredns-1", "rs1", nil), "kube-system"); err != nil {
					t.Error(err)
				}
				if tc.replaced {
					if err := client.Tracker().Add(addonDeployment("coredns", "d2")); err != nil {
						t.Error(err)
					}
				}
			}
			client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
				if tc.during {
					deleteController()
				}
				return false, nil, nil
			})
			metricsRestarts, marks := 0, 0
			client.PrependReactor("patch", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				marks++
				return false, nil, nil
			})
			client.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				handled, patched, err := k8stesting.ObjectReaction(client.Tracker())(action)
				if err != nil {
					return handled, patched, err
				}
				if action.(k8stesting.PatchAction).GetName() == "coredns" {
					deleteController()
					return handled, patched, nil
				}
				// The controller of metrics works and replaces its pod.
				if err := client.Tracker().Delete(podsResource, "kube-system", metricsPod(metricsRestarts).Name); err != nil {
					t.Error(err)
				}
				metricsRestarts++
				next := metricsPod(metricsRestarts)
				next.Annotations = patched.(*appsv1.Deployment).Spec.Template.Annotations
				if err := client.Tracker().Add(next); err != nil {
					t.Error(err)
				}
				return handled, patched, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := agentOf(s).RestartAddons(ctx); err == nil || !strings.Contains(err.Error(), "kube-system/Deployment/coredns") {
				t.Fatalf("the first attempt: %v, want an error for coredns", err)
			}
			restartsBefore, marksBefore := metricsRestarts, marks
			for range 2 {
				if _, err := agentOf(s).RestartAddons(ctx); err == nil || !strings.HasSuffix(err.Error(), "no add-on replaces any more: kube-system/coredns-1-a") {
					t.Fatalf("a retry while the old pod runs: %v, want an error that names it", err)
				}
				if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || !slices.Equal(left, tc.gate) {
					t.Errorf("to restart while the old pod runs: %v, %v, want %v", left, err, tc.gate)
				}
			}
			if metricsRestarts != restartsBefore || marks != marksBefore {
				t.Errorf("the blocked retries restarted metrics %d times and marked %d pods", metricsRestarts-restartsBefore, marks-marksBefore)
			}
			if err := client.Tracker().Delete(podsResource, "kube-system", "coredns-1-a"); err != nil {
				t.Fatal(err)
			}
			// The orphaned ReplicaSet replaces the pod.
			if err := client.Tracker().Add(podOf("coredns-1-b", "p2", controlledBy("ReplicaSet", "coredns-1", "rs1"))); err != nil {
				t.Fatal(err)
			}
			if _, err := agentOf(s).RestartAddons(ctx); err != nil {
				t.Errorf("a retry once the old pod is gone: %v", err)
			}
			if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || len(left) != 0 {
				t.Errorf("to restart once the old pod is gone: %v, %v", left, err)
			}
		})
	}
}

// TestRestartAddonsAdoptedPod checks a replacement of an add-on's controller that adopts the old
// pod. The retry restarts the replacement and passes once its controller has replaced the pod.
func TestRestartAddonsAdoptedPod(t *testing.T) {
	s, _, _ := memberNode(t)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	client := withAPI(s, rootCAs(share.CABundle()), addonDeployment("coredns", "d1"),
		replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")))
	restarts := 0
	client.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		handled, patched, err := k8stesting.ObjectReaction(client.Tracker())(action)
		if err != nil {
			return handled, patched, err
		}
		if restarts++; restarts > 1 {
			return handled, patched, client.Tracker().Delete(podsResource, "kube-system", "coredns-1-a")
		}
		if err := client.Tracker().Delete(deploymentsResource, "kube-system", "coredns"); err != nil {
			t.Error(err)
		}
		if err := client.Tracker().Add(addonDeployment("coredns", "d2")); err != nil {
			t.Error(err)
		}
		if err := client.Tracker().Update(replicaSetsResource, replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d2")), "kube-system"); err != nil {
			t.Error(err)
		}
		return handled, patched, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := agentOf(s).RestartAddons(ctx); err == nil || !strings.Contains(err.Error(), "kube-system/Deployment/coredns was replaced") {
		t.Fatalf("the first attempt: %v, want an error for coredns", err)
	}
	if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || !slices.Equal(left, []string{"kube-system/Deployment/coredns", "kube-system/Pod/coredns-1-a"}) {
		t.Errorf("to restart after the first attempt: %v, %v, want coredns and its old pod", left, err)
	}
	if _, err := agentOf(s).RestartAddons(ctx); err != nil || restarts != 2 {
		t.Errorf("the retry: %v after %d restarts, want 2", err, restarts)
	}
	if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || len(left) != 0 {
		t.Errorf("to restart after the retry: %v, %v", left, err)
	}
}

// TestRestartAddonsMarksPodsAfterTheWait checks that a retry also waits for a pod that started when
// the control plane trusted both CAs, but before kube-root-ca.crt had them.
func TestRestartAddonsMarksPodsAfterTheWait(t *testing.T) {
	old, next := secretsCA(t), secretsCA(t)
	client := fake.NewClientset(rootCAs(old), addonDeployment("coredns", "d1"), replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")))
	reads := 0
	client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		reads++
		if reads == 2 {
			if err := client.Tracker().Add(podOf("coredns-1-late", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1"))); err != nil {
				t.Error(err)
			}
			if err := client.Tracker().Update(configMapsResource, rootCAs(old+next), "kube-system"); err != nil {
				t.Error(err)
			}
		}
		return false, nil, nil
	})
	client.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		handled, patched, err := k8stesting.ObjectReaction(client.Tracker())(action)
		if err == nil {
			err = client.Tracker().Delete(deploymentsResource, "kube-system", "coredns")
		}
		return handled, patched, err
	})
	rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := rollout.restart(ctx, old+next); err == nil {
		t.Fatal("the first attempt passed")
	}
	if _, _, err := rollout.restart(ctx, old+next); err == nil || !strings.HasSuffix(err.Error(), "kube-system/coredns-1-late") {
		t.Errorf("a retry while the pod with the old CA runs: %v, want an error that names it", err)
	}
}

// TestRestartAddonsMarksPodsDuringTheWait checks a pod that starts during the wait for
// kube-root-ca.crt and whose controller is deleted before the wait ends. The retries name it like
// the older pod, and pass once both are gone.
func TestRestartAddonsMarksPodsDuringTheWait(t *testing.T) {
	old, next := secretsCA(t), secretsCA(t)
	owner := controlledBy("ReplicaSet", "coredns-1", "rs1")
	client := fake.NewClientset(rootCAs(old), addonDeployment("coredns", "d1"),
		replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), podOf("coredns-1-a", "p1", owner))
	reads := 0
	client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		var err error
		switch reads++; reads {
		case 2:
			err = client.Tracker().Add(podOf("coredns-1-late", "p2", owner))
		case 6:
			// The garbage collector orphans the ReplicaSet, which keeps its pods.
			err = errors.Join(client.Tracker().Delete(deploymentsResource, "kube-system", "coredns"),
				client.Tracker().Update(replicaSetsResource, replicaSet("coredns-1", "rs1", nil), "kube-system"))
		case 8:
			err = client.Tracker().Update(configMapsResource, rootCAs(old+next), "kube-system")
		}
		if err != nil {
			t.Error(err)
		}
		return false, nil, nil
	})
	rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := rollout.restart(ctx, old+next); err == nil || !strings.Contains(err.Error(), "kube-system/Deployment/coredns disappeared") {
		t.Fatalf("the first attempt: %v, want an error for coredns", err)
	}
	for _, tc := range []struct{ left, deleted string }{
		{"kube-system/coredns-1-a, kube-system/coredns-1-late", "coredns-1-a"},
		{"kube-system/coredns-1-late", "coredns-1-late"},
	} {
		if _, _, err := rollout.restart(ctx, old+next); err == nil || !strings.HasSuffix(err.Error(), "no add-on replaces any more: "+tc.left) {
			t.Errorf("a retry: %v, want an error that names %s", err, tc.left)
		}
		if err := client.Tracker().Delete(podsResource, "kube-system", tc.deleted); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := rollout.restart(ctx, old+next); err != nil {
		t.Errorf("a retry once both pods are gone: %v", err)
	}
}

// TestRestartAddonsRequestsPerNamespace checks that a restart lists the pods and ReplicaSets of a
// namespace equally often with one add-on namespace and with ten, if kube-root-ca.crt is current in
// all of them. The agent's client sends five requests per second, so listing every namespace in the
// wait for each of them would take longer than the hook has on a cluster with many add-ons.
func TestRestartAddonsRequestsPerNamespace(t *testing.T) {
	bundle := secretsCA(t)
	listsOfOne := func(namespaces int) int {
		var objects []runtime.Object
		for i := range namespaces {
			namespace := fmt.Sprintf("addon-%d", i)
			cas, addon := rootCAs(bundle), addonDeployment("addon", types.UID(namespace))
			cas.Namespace, addon.Namespace = namespace, namespace
			objects = append(objects, cas, addon)
		}
		client := fake.NewClientset(objects...)
		rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if restarted, _, err := rollout.restart(ctx, bundle); err != nil || len(restarted) != namespaces {
			t.Fatalf("restarted %v, %v, want the add-ons of %d namespaces", restarted, err, namespaces)
		}
		lists := 0
		for _, action := range client.Actions() {
			if action.GetVerb() == "list" && action.GetNamespace() == "addon-0" {
				lists++
			}
		}
		return lists
	}
	if one, ten := listsOfOne(1), listsOfOne(10); one == 0 || ten != one {
		t.Errorf("a restart lists the objects of a namespace %d times with one add-on namespace and %d times with ten", one, ten)
	}
}

// TestRestartAddonsCompletesTheMarks checks a restart for the service-account key that is
// interrupted while it marks the pods of two templates, which an earlier rollout left. The digest
// of the CAs is current all the time, so only the marks tell that the restart did not begin. The
// retry has to begin it, or the pod of the current template would keep a token of the old key.
func TestRestartAddonsCompletesTheMarks(t *testing.T) {
	bundle := secretsCA(t)
	digest, err := rootCAsDigest(bundle)
	if err != nil {
		t.Fatal(err)
	}
	coredns := addonDeployment("coredns", "d1")
	coredns.Spec.Template.Annotations = map[string]string{rootCAsAnnotation: digest, restartedAnnotation: "2026-12-09T10:14:02Z"}
	current := podOf("coredns-2-a", "p2", controlledBy("ReplicaSet", "coredns-2", "rs2"))
	current.Annotations = coredns.Spec.Template.Annotations
	client := fake.NewClientset(rootCAs(bundle), coredns, current, podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")),
		replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), replicaSet("coredns-2", "rs2", controlledBy("Deployment", "coredns", "d1")))
	endPod := func(name string) {
		if err := client.Tracker().Delete(podsResource, "kube-system", name); err != nil && !apierrors.IsNotFound(err) {
			t.Error(err)
		}
	}
	patches, restarts, reads := 0, 0, 0
	var marked []string
	client.PrependReactor("patch", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if patches++; patches == 2 {
			return true, nil, errors.New("etcdserver: request timed out")
		}
		marked = append(marked, action.(k8stesting.PatchAction).GetName())
		return false, nil, nil
	})
	client.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		restarts++
		endPod("coredns-1-a")
		endPod("coredns-2-a")
		return false, nil, nil
	})
	client.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		// The earlier rollout ends in the retry's wait for the rollout.
		if reads++; reads == 2 {
			endPod("coredns-1-a")
		}
		return false, nil, nil
	})
	rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := rollout.restart(ctx, bundle); err == nil || !strings.Contains(err.Error(), "request timed out") || restarts != 0 {
		t.Fatalf("the first attempt: %v after %d restarts, want the error of the second mark", err, restarts)
	}
	_, _, err = rollout.restart(ctx, bundle)
	slices.Sort(marked)
	if err != nil || restarts != 1 || !slices.Equal(marked, []string{"coredns-1-a", "coredns-2-a"}) {
		t.Errorf("the retry: %v after %d restarts with %v marked, want one restart and both pods marked", err, restarts, marked)
	}
}

// memberInBubble returns a control plane that is an etcd member, and its CA bundle. It has no etcd,
// so a test can use it in a bubble.
func memberInBubble(t *testing.T) (*testNode, string) {
	t.Helper()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	write(t, s.k.state.BootstrappedMarker(), "")
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	return s, share.CABundle()
}

// slowAddon returns a node whose cluster has one add-on, coredns. After its restart the new pod
// does not become Ready and the old one stays, so an attempt fails once its context ends. Use it in
// a bubble.
func slowAddon(t *testing.T) (*testNode, *fake.Clientset) {
	t.Helper()
	s, bundle := memberInBubble(t)
	coredns := addonDeployment("coredns", "d1")
	coredns.Status = appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1}
	client := withAPI(s, rootCAs(bundle), coredns, replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")),
		podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")))
	restarts := 0
	client.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		handled, patched, err := k8stesting.ObjectReaction(client.Tracker())(action)
		if err != nil {
			return handled, patched, err
		}
		if restarts++; restarts > 1 {
			t.Error("a later attempt restarted coredns again")
			return handled, patched, nil
		}
		next := podOf("coredns-2-a", "p2", controlledBy("ReplicaSet", "coredns-2", "rs2"))
		next.Annotations = patched.(*appsv1.Deployment).Spec.Template.Annotations
		if err := client.Tracker().Add(next); err != nil {
			t.Error(err)
		}
		if err := client.Tracker().Add(replicaSet("coredns-2", "rs2", controlledBy("Deployment", "coredns", "d1"))); err != nil {
			t.Error(err)
		}
		return handled, patched, nil
	})
	return s, client
}

// failedAttempt makes an attempt that ends before the rollout of slowAddon's coredns does. In a
// bubble the time passes only in the waits, so the attempt always reaches the one for the rollout.
func failedAttempt(t *testing.T, s *testNode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := agentOf(s).RestartAddons(ctx); err == nil || !strings.Contains(err.Error(), "kube-system/Deployment/coredns to roll out") {
		t.Fatalf("an attempt during the rollout: %v, want an error for coredns", err)
	}
}

// TestRestartAddonsGoesOn checks a rollout that outlasts an attempt. The gate names the old pod,
// and the next attempt waits for the rollout instead of beginning it again.
func TestRestartAddonsGoesOn(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s, client := slowAddon(t)
		failedAttempt(t, s)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || !slices.Equal(left, []string{"kube-system/Pod/coredns-1-a"}) {
			t.Errorf("to restart during the rollout: %v, %v, want the old pod", left, err)
		}
		// The new pod becomes Ready during the next attempt, and the controller removes the old one.
		reads := 0
		client.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
			handled, read, err := k8stesting.ObjectReaction(client.Tracker())(action)
			if reads++; err != nil || reads < 3 {
				return handled, read, err
			}
			if reads == 3 {
				if err := client.Tracker().Delete(podsResource, "kube-system", "coredns-1-a"); err != nil {
					t.Error(err)
				}
			}
			read.(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
			return handled, read, nil
		})
		result, err := agentOf(s).RestartAddons(ctx)
		if err != nil || !slices.Equal(result.Restarted, []string{"kube-system/Deployment/coredns"}) {
			t.Errorf("the next attempt: %v, %v", result, err)
		}
		if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || len(left) != 0 {
			t.Errorf("to restart after the rollout: %v, %v", left, err)
		}
	})
}

// TestAddonThatCannotRollOut checks the way past an add-on whose new pod never becomes Ready. The
// gate names its old pod after every attempt. Once that pod is deleted, the gate passes without
// another attempt, although the ReplicaSet of the old template replaced the pod.
func TestAddonThatCannotRollOut(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s, client := slowAddon(t)
		ctx := context.Background()
		for range 2 {
			failedAttempt(t, s)
			if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || !slices.Equal(left, []string{"kube-system/Pod/coredns-1-a"}) {
				t.Errorf("to restart after a failed attempt: %v, %v, want the old pod", left, err)
			}
		}
		if err := client.Tracker().Delete(podsResource, "kube-system", "coredns-1-a"); err != nil {
			t.Fatal(err)
		}
		if err := client.Tracker().Add(podOf("coredns-1-b", "p3", controlledBy("ReplicaSet", "coredns-1", "rs1"))); err != nil {
			t.Fatal(err)
		}
		if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || len(left) != 0 {
			t.Errorf("to restart once the old pod is deleted: %v, %v", left, err)
		}
	})
}

// TestRestartAddonsSkipsUnscheduledPods checks an add-on whose pods no node takes. Its controller
// may never remove the old one, which holds no CAs and no token, so the gate does not wait for it.
func TestRestartAddonsSkipsUnscheduledPods(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s, client := slowAddon(t)
		pending := podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1"))
		pending.Spec.NodeName, pending.Status.Phase = "", corev1.PodPending
		if err := client.Tracker().Update(podsResource, pending, "kube-system"); err != nil {
			t.Fatal(err)
		}
		failedAttempt(t, s)
		ctx := context.Background()
		pod, err := client.CoreV1().Pods("kube-system").Get(ctx, "coredns-1-a", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(pod.Labels) != 0 {
			t.Errorf("the pod without a node has the labels %v", pod.Labels)
		}
		if left, err := agentOf(s).AddonsToRestart(ctx); err != nil || len(left) != 0 {
			t.Errorf("to restart after the failed attempt: %v, %v", left, err)
		}
	})
}

// TestRestartAddonsSkipsPodsBeingDeleted checks marked pods on a lost node, whose kubelet never
// confirms their end. Neither a restart nor the gate waits for them, with or without an add-on that
// still controls them.
func TestRestartAddonsSkipsPodsBeingDeleted(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s, bundle := memberInBubble(t)
		lost := func(name string, uid types.UID, owner []metav1.OwnerReference) *corev1.Pod {
			p := podOf(name, uid, owner)
			now := metav1.Now()
			p.Labels, p.DeletionTimestamp = map[string]string{replaceLabel: "true"}, &now
			return p
		}
		withAPI(s, rootCAs(bundle), addonDeployment("coredns", "d1"), replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")),
			lost("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")), lost("removed-1-a", "p2", controlledBy("ReplicaSet", "removed-1", "rs2")))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := agentOf(s).RestartAddons(ctx); err != nil {
			t.Errorf("the restart: %v", err)
		}
		if left, err := agentOf(s).AddonsToRestart(context.Background()); err != nil || len(left) != 0 {
			t.Errorf("to restart: %v, %v", left, err)
		}
	})
}

// TestRestartAddonsWaitsForItsOldPods checks an add-on whose status says that it rolled out while a
// pod from before the restart still runs. The restart ends only after that pod.
func TestRestartAddonsWaitsForItsOldPods(t *testing.T) {
	bundle := secretsCA(t)
	client := fake.NewClientset(rootCAs(bundle), addonDeployment("coredns", "d1"),
		replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")))
	restarted, lists := false, 0
	client.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		restarted = true
		return false, nil, nil
	})
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !restarted {
			return false, nil, nil
		}
		if lists++; lists == 3 {
			return false, nil, client.Tracker().Delete(podsResource, "kube-system", "coredns-1-a")
		}
		return false, nil, nil
	})
	rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := rollout.restart(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Pods("kube-system").Get(ctx, "coredns-1-a", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the restart ended while the old pod runs: %v", err)
	}
}

// TestRestartAddonsTwiceInASecond checks that a second restart within one second changes the pod
// template again. Otherwise the controller would not replace the pods.
func TestRestartAddonsTwiceInASecond(t *testing.T) {
	bundle := secretsCA(t)
	client := fake.NewClientset(rootCAs(bundle), addonDeployment("coredns", "d1"))
	start := time.Date(2026, 12, 9, 10, 14, 2, 0, time.UTC)
	var stamps []string
	for i := range 2 {
		now := func() time.Time { return start.Add(time.Duration(i) * time.Millisecond) }
		rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: now}
		if _, _, err := rollout.restart(t.Context(), bundle); err != nil {
			t.Fatal(err)
		}
		d, err := client.AppsV1().Deployments("kube-system").Get(t.Context(), "coredns", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		stamps = append(stamps, d.Spec.Template.Annotations[restartedAnnotation])
	}
	if stamps[0] == stamps[1] {
		t.Errorf("both restarts set %s to %s", restartedAnnotation, stamps[0])
	}
}

// TestRestartAddonsMarksOnlyItsPods checks that a restart does not change the pods of other
// workloads, nor those of an add-on whose pods it does not replace. The patch names the pod's UID,
// so that it cannot mark a new pod with the same name.
func TestRestartAddonsMarksOnlyItsPods(t *testing.T) {
	bundle := secretsCA(t)
	user := addonDeployment("web", "u1")
	user.ManagedFields[0].Manager = "kubectl"
	onDelete := &appsv1.DaemonSet{ObjectMeta: addonDeployment("on-delete", "ds1").ObjectMeta,
		Spec: appsv1.DaemonSetSpec{UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}}}
	client := fake.NewClientset(rootCAs(bundle), user, onDelete, addonDeployment("coredns", "d1"),
		replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), replicaSet("web-1", "rs2", controlledBy("Deployment", "web", "u1")),
		podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")),
		podOf("web-1-a", "p2", controlledBy("ReplicaSet", "web-1", "rs2")),
		podOf("on-delete-a", "p3", controlledBy("DaemonSet", "on-delete", "ds1")),
		podOf("bare", "p4", nil))
	var marked []string
	client.PrependReactor("patch", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		var patch corev1.Pod
		if err := json.Unmarshal(action.(k8stesting.PatchAction).GetPatch(), &patch); err != nil {
			t.Error(err)
		}
		marked = append(marked, action.(k8stesting.PatchAction).GetName()+" with the UID "+string(patch.UID))
		return false, nil, nil
	})
	client.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return false, nil, client.Tracker().Delete(podsResource, "kube-system", "coredns-1-a")
	})
	rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, notWaited, err := rollout.restart(ctx, bundle); err != nil || !slices.Equal(notWaited, []string{"kube-system/DaemonSet/on-delete"}) {
		t.Fatalf("not waited for %v, %v", notWaited, err)
	}
	if !slices.Equal(marked, []string{"coredns-1-a with the UID p1"}) {
		t.Errorf("marked %v, want the pod of coredns alone, with its UID", marked)
	}
}

// TestRestartAddonsUpdateStrategyChanges checks a DaemonSet that begins to roll out on its own after
// the restart left out its pods, before the restart reads it again or between that and the patch.
// Nothing restarts and the gate does not pass. The next attempt marks the pod before the restart.
func TestRestartAddonsUpdateStrategyChanges(t *testing.T) {
	for _, before := range []string{"get", "patch"} {
		t.Run("before the "+before, func(t *testing.T) {
			bundle := secretsCA(t)
			agent := &appsv1.DaemonSet{ObjectMeta: addonDeployment("agent", "ds1").ObjectMeta,
				Spec:   appsv1.DaemonSetSpec{UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}},
				Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberAvailable: 1}}
			agent.ResourceVersion = "7"
			client := fake.NewClientset(rootCAs(bundle), agent, podOf("agent-a", "p1", controlledBy("DaemonSet", "agent", "ds1")))
			changed, restarts := false, 0
			names := func(action k8stesting.Action, version string) {
				if patch := string(action.(k8stesting.PatchAction).GetPatch()); !strings.Contains(patch, `"resourceVersion":"`+version+`"`) {
					t.Errorf("the patch %s does not name the version %s, which was read", patch, version)
				}
			}
			client.PrependReactor("patch", "daemonsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				names(action, "8")
				pod, err := client.Tracker().Get(podsResource, "kube-system", "agent-a")
				if err != nil {
					return true, nil, err
				}
				if pod.(*corev1.Pod).Labels[replaceLabel] == "" {
					t.Error("the DaemonSet restarts while its old pod has no mark")
				}
				restarts++
				return false, nil, client.Tracker().Delete(podsResource, "kube-system", "agent-a")
			})
			client.PrependReactor(before, "daemonsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if changed {
					return false, nil, nil
				}
				changed = true
				rolling := agent.DeepCopy()
				rolling.ResourceVersion = "8"
				rolling.Spec.UpdateStrategy.Type = appsv1.RollingUpdateDaemonSetStrategyType
				if err := client.Tracker().Update(action.GetResource(), rolling, "kube-system"); err != nil {
					t.Error(err)
				}
				if before == "patch" {
					names(action, "7")
					return true, nil, apierrors.NewConflict(action.GetResource().GroupResource(), "agent", errors.New("the object has been modified"))
				}
				return false, nil, nil
			})
			rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			restarted, _, err := rollout.restart(ctx, bundle)
			if err == nil || !strings.Contains(err.Error(), "kube-system/DaemonSet/agent: its update strategy") || len(restarted) != 0 || restarts != 0 {
				t.Fatalf("restarted %v, %v after %d restarts, want an error and no restart", restarted, err, restarts)
			}
			left, err := notRestarted(ctx, client.AppsV1(), bundle)
			if err != nil || !slices.Equal(left, []string{"kube-system/DaemonSet/agent"}) {
				t.Errorf("not restarted: %v, %v, want the DaemonSet", left, err)
			}
			restarted, notWaited, err := rollout.restart(ctx, bundle)
			if err != nil || !slices.Equal(restarted, []string{"kube-system/DaemonSet/agent"}) || len(notWaited) != 0 || restarts != 1 {
				t.Errorf("the retry restarted %v, did not wait for %v, %v after %d restarts", restarted, notWaited, err, restarts)
			}
		})
	}
}

// TestMarkRefused checks a pod whose mark the API server refuses. If a new pod has its name, the
// old one is gone and the restart goes on. After any other refusal nothing restarts, because a
// later attempt could not find the pod.
func TestMarkRefused(t *testing.T) {
	podKind := corev1.SchemeGroupVersion.WithKind("Pod").GroupKind()
	for _, tc := range []struct {
		name    string
		refusal error
		want    []string
	}{
		{"a new pod has its name", apierrors.NewInvalid(podKind, "coredns-1-a", field.ErrorList{
			field.Invalid(field.NewPath("metadata", "uid"), "p1", "field is immutable")}), []string{"kube-system/Deployment/coredns"}},
		{"a policy forbids the label", apierrors.NewInvalid(podKind, "coredns-1-a", field.ErrorList{
			field.Invalid(field.NewPath("metadata", "labels"), replaceLabel, "forbidden")}), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := secretsCA(t)
			client := fake.NewClientset(rootCAs(bundle), addonDeployment("coredns", "d1"),
				replicaSet("coredns-1", "rs1", controlledBy("Deployment", "coredns", "d1")), podOf("coredns-1-a", "p1", controlledBy("ReplicaSet", "coredns-1", "rs1")))
			client.PrependReactor("patch", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, tc.refusal })
			rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: time.Millisecond, now: time.Now}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			restarted, _, err := rollout.restart(ctx, bundle)
			if !slices.Equal(restarted, tc.want) || (err == nil) != (tc.want != nil) {
				t.Errorf("restarted %v, %v, want %v", restarted, err, tc.want)
			}
		})
	}
}

// TestRestarting checks when a retry leaves a workload to its controller.
func TestRestarting(t *testing.T) {
	pod := func(marked bool, restartedAt string) corev1.Pod {
		p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{restartedAnnotation: restartedAt}}}
		if marked {
			p.Labels = map[string]string{replaceLabel: "true"}
		}
		return p
	}
	w := workload{restartedAt: "t1", rootCAs: "current"}
	for _, tc := range []struct {
		name string
		pods []corev1.Pod
		cas  string
		want bool
	}{
		{"no pod is marked", []corev1.Pod{pod(false, "t0"), pod(false, "t1")}, "current", false},
		{"marked, but the template did not change since", []corev1.Pod{pod(true, "t1")}, "current", false},
		{"a marked and a new pod", []corev1.Pod{pod(true, "t0"), pod(false, "t1")}, "current", true},
		{"marked pods of the old and of the current template", []corev1.Pod{pod(true, "t0"), pod(true, "t1")}, "current", false},
		{"restarted with the CAs of another phase", []corev1.Pod{pod(true, "t0")}, "next", false},
	} {
		if got := w.restarting(tc.pods, tc.cas); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
