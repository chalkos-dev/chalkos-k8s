package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// The steps of a rotation the agent runs.
type rotationStepName int

const (
	stepCountEncrypted rotationStepName = iota
	stepRewriteEncrypted
	stepListTokenSecrets
	stepRestartAddons
	stepRenewKubeletServing
)

// encryptedObjects is how many objects of a resource etcd holds under a key.
type encryptedObjects struct {
	Resource, Key string
	Objects       uint64
}

// stepResponse is what a step gave.
type stepResponse struct {
	Encrypted                          []*encryptedObjects
	Rewritten                          uint64
	TokenSecrets, Restarted, NotWaited []string
}

// rotationStep runs a step through the agent's methods.
func rotationStep(ctx context.Context, s *testNode, step rotationStepName) (*stepResponse, error) {
	a := agentOf(s)
	resp := &stepResponse{}
	encrypted := func(e Encrypted) {
		for _, key := range slices.Sorted(maps.Keys(e.ByKey)) {
			resp.Encrypted = append(resp.Encrypted, &encryptedObjects{Resource: "secrets", Key: key, Objects: e.ByKey[key]})
		}
	}
	switch step {
	case stepCountEncrypted:
		e, err := a.Encrypted(ctx)
		if err != nil {
			return nil, err
		}
		encrypted(e)
	case stepRewriteEncrypted:
		n, e, err := a.Reencrypt(ctx)
		if err != nil {
			return nil, err
		}
		resp.Rewritten = n
		encrypted(e)
	case stepListTokenSecrets:
		names, err := a.TokenSecrets(ctx)
		if err != nil {
			return nil, err
		}
		resp.TokenSecrets = names
	case stepRestartAddons:
		r, err := a.RestartAddons(ctx)
		if err != nil {
			return nil, err
		}
		resp.Restarted, resp.NotWaited = r.Restarted, r.NotWaited
	case stepRenewKubeletServing:
		if err := a.RenewKubeletServing(ctx); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// withAPI makes the node reach a fake API server holding the objects.
func withAPI(s *testNode, objects ...runtimeObject) *fake.Clientset {
	client := fake.NewClientset(objects...)
	s.k.hooks.APIClient = func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) { return client, nil }
	s.k.timing.Poll = 10 * time.Millisecond
	return client
}

func counts(encrypted []*encryptedObjects) map[string]uint64 {
	m := map[string]uint64{}
	for _, e := range encrypted {
		m[e.Resource+"/"+e.Key] = e.Objects
	}
	return m
}

// TestCountEncrypted checks the count of the objects etcd holds under each key against an etcd
// member, over more objects than one page.
func TestCountEncrypted(t *testing.T) {
	s, cli, _ := memberNode(t)
	ctx := context.Background()
	for i := range 450 {
		if _, err := cli.Put(ctx, fmt.Sprintf("/registry/secrets/default/old-%03d", i), "k8s:enc:secretbox:v1:chalkos:\x00ciphertext"); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"/registry/secrets/kube-system/new":  "k8s:enc:secretbox:v1:chalkos-20261009t120000z:ciphertext:with:colons",
		"/registry/secrets/default/plain":    "k8s\x00\n\x0fv1\x12\x06Secret",
		"/registry/configmaps/default/other": "k8s:enc:secretbox:v1:chalkos:not-a-secret",
		"/registry/secretsx/default/other":   "k8s:enc:secretbox:v1:chalkos:not-a-secret",
	} {
		if _, err := cli.Put(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := rotationStep(ctx, s, stepCountEncrypted)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]uint64{"secrets/chalkos": 450, "secrets/chalkos-20261009t120000z": 1, "secrets/": 1}
	if got := counts(resp.Encrypted); !mapsEqual(got, want) {
		t.Errorf("counts %v, want %v", got, want)
	}
}

func mapsEqual(a, b map[string]uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestRewriteEncrypted checks that every Secret is updated unchanged and the counts follow.
func TestRewriteEncrypted(t *testing.T) {
	s, _, _ := memberNode(t)
	var objects []runtimeObject
	for i := range 3 {
		objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: fmt.Sprintf("s%d", i)}, Data: map[string][]byte{"k": []byte("v")}})
	}
	client := withAPI(s, objects...)
	resp, err := rotationStep(context.Background(), s, stepRewriteEncrypted)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Rewritten != 3 {
		t.Errorf("rewrote %d secrets, want 3", resp.Rewritten)
	}
	updates := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "update" && a.GetResource().Resource == "secrets" {
			updates++
		}
	}
	if updates != 3 {
		t.Errorf("%d updates, want one of each secret", updates)
	}
	for _, name := range []string{"s0", "s1", "s2"} {
		got, err := client.CoreV1().Secrets("ns").Get(context.Background(), name, metav1.GetOptions{})
		if err != nil || string(got.Data["k"]) != "v" {
			t.Errorf("%s changed: %v", name, err)
		}
	}
}

func TestListTokenSecrets(t *testing.T) {
	s, _, _ := memberNode(t)
	withAPI(s,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "legacy"}, Type: corev1.SecretTypeServiceAccountToken},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "legacy"}, Type: corev1.SecretTypeServiceAccountToken},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "opaque"}, Type: corev1.SecretTypeOpaque},
	)
	resp, err := rotationStep(context.Background(), s, stepListTokenSecrets)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resp.TokenSecrets, []string{"a/legacy", "b/legacy"}) {
		t.Errorf("token secrets %v", resp.TokenSecrets)
	}
}

// TestRestartAddons checks that the workloads chalkd applied restart once kube-root-ca.crt holds
// every Kubernetes CA, and that the step waits until they rolled out. They include those of
// another control plane's Addon documents, which the node's own objects lack, and exclude what
// another manager applied.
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
				ManagedFields: []metav1.ManagedFieldsEntry{{Manager: manager, Operation: metav1.ManagedFieldsOperationApply}}}
		}
		client := withAPI(s,
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-flannel", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": other}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": share.CABundle()}},
			&appsv1.Deployment{ObjectMeta: meta("kube-system", "coredns", kapply.FieldManager), Spec: appsv1.DeploymentSpec{Replicas: &two},
				Status: appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}},
			&appsv1.DaemonSet{ObjectMeta: meta("kube-flannel", "kube-flannel-ds", kapply.FieldManager),
				Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, UpdatedNumberScheduled: 1, NumberAvailable: 2}},
			// An Addon document of another control plane, which this node does not hold.
			&appsv1.Deployment{ObjectMeta: meta("monitoring", "exporter", kapply.FieldManager),
				Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}},
			// The cluster's own workload, which kubectl applied.
			&appsv1.Deployment{ObjectMeta: meta("default", "web", "kubectl"),
				Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}},
		)
		ctx := context.Background()

		// kube-flannel's kube-root-ca.crt holds another CA: nothing restarts.
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if _, err := rotationStep(short, s, stepRestartAddons); err == nil || !strings.Contains(err.Error(), "kube-root-ca.crt of kube-flannel") {
			t.Fatalf("err = %v, want a wait for kube-flannel's kube-root-ca.crt", err)
		}
		if d, _ := client.AppsV1().Deployments("kube-system").Get(ctx, "coredns", metav1.GetOptions{}); d.Spec.Template.Annotations[restartedAnnotation] != "" {
			t.Error("coredns restarted before every namespace trusted the CAs")
		}

		// Once it holds the CAs, the workloads restart, and the step waits for flannel's rollout.
		cm, _ := client.CoreV1().ConfigMaps("kube-flannel").Get(ctx, "kube-root-ca.crt", metav1.GetOptions{})
		cm.Data["ca.crt"] = share.CABundle()
		if _, err := client.CoreV1().ConfigMaps("kube-flannel").Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(100 * time.Millisecond)
			ds, _ := client.AppsV1().DaemonSets("kube-flannel").Get(ctx, "kube-flannel-ds", metav1.GetOptions{})
			ds.Status.UpdatedNumberScheduled = 2
			client.AppsV1().DaemonSets("kube-flannel").UpdateStatus(ctx, ds, metav1.UpdateOptions{})
		}()
		resp, err := rotationStep(ctx, s, stepRestartAddons)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"kube-system/Deployment/coredns", "monitoring/Deployment/exporter", "kube-flannel/DaemonSet/kube-flannel-ds"}; !slices.Equal(resp.Restarted, want) {
			t.Errorf("restarted %v, want %v", resp.Restarted, want)
		}
		if d, _ := client.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{}); d.Spec.Template.Annotations[restartedAnnotation] != "" {
			t.Error("the cluster's own workload restarted")
		}
		d, _ := client.AppsV1().Deployments("kube-system").Get(ctx, "coredns", metav1.GetOptions{})
		ds, _ := client.AppsV1().DaemonSets("kube-flannel").Get(ctx, "kube-flannel-ds", metav1.GetOptions{})
		if d.Spec.Template.Annotations[restartedAnnotation] == "" || ds.Spec.Template.Annotations[restartedAnnotation] == "" {
			t.Error("a workload's pod template was not changed")
		}
		if ds.Status.UpdatedNumberScheduled != 2 {
			t.Error("the step ended before flannel rolled out")
		}
	})
}

// secretsCA is the certificate of a CA of other secrets.
func secretsCA(t *testing.T) string {
	t.Helper()
	share := agenttest.Secrets(t, k8s.KindControlPlane, "n1")
	return share.CA.Certificate
}

// TestRenewKubeletServing checks that the kubelet's serving certificates are removed and the
// kubelet restarted, on workers too.
func TestRenewKubeletServing(t *testing.T) {
	s := kubernetesNode(t, k8s.KindWorker, true)
	restarted := 0
	s.k.hooks.RestartKubelet = func(context.Context) error { restarted++; return nil }
	p := s.k.state
	for _, name := range []string{"kubelet-server-2026-10-08.pem", "kubelet-client-current.pem"} {
		write(t, filepath.Join(p.KubeletPKI, name), "pem")
	}
	if err := os.Symlink("kubelet-server-2026-10-08.pem", p.KubeletServing()); err != nil {
		t.Fatal(err)
	}
	if _, err := rotationStep(context.Background(), s, stepRenewKubeletServing); err != nil {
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
	// A worker runs none of the control plane's steps.
	if _, err := rotationStep(context.Background(), s, stepCountEncrypted); !refused(err, ReasonNotControlPlane) {
		t.Errorf("a worker counted encrypted objects: %v", err)
	}
}

// runtimeObject is an object the fake API server holds.
type runtimeObject = runtime.Object

// TestRewriteEncryptedRetriesAndSkips checks that a Secret changed since it was listed is read
// again and rewritten, and that one deleted since is skipped.
func TestRewriteEncryptedRetriesAndSkips(t *testing.T) {
	s, _, _ := memberNode(t)
	var objects []runtimeObject
	for i := range 3 {
		objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: fmt.Sprintf("s%d", i)}, Data: map[string][]byte{"k": []byte("v")}})
	}
	client := withAPI(s, objects...)
	conflicted := false
	client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		secret := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		switch {
		case secret.Name == "s1" && !conflicted:
			conflicted = true
			return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), "s1", errors.New("the object has been modified"))
		case secret.Name == "s2":
			return true, nil, apierrors.NewNotFound(corev1.Resource("secrets"), "s2")
		}
		return false, nil, nil
	})
	resp, err := rotationStep(context.Background(), s, stepRewriteEncrypted)
	if err != nil {
		t.Fatal(err)
	}
	if !conflicted || resp.Rewritten != 2 {
		t.Errorf("rewrote %d secrets after a conflict on s1 and s2 deleted, want 2", resp.Rewritten)
	}
	gets := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "get" && a.GetResource().Resource == "secrets" {
			gets++
		}
	}
	if gets != 1 {
		t.Errorf("%d reads of a Secret, want s1 read again after its conflict", gets)
	}
}

// TestRewriteEncryptedPages checks that the rewrite lists Secrets in pages, and starts over when
// the list it pages through expired, rewriting each Secret once.
func TestRewriteEncryptedPages(t *testing.T) {
	s, _, _ := memberNode(t)
	var objects []runtimeObject
	var all []corev1.Secret
	for i := range 5 {
		secret := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: fmt.Sprintf("s%d", i)}}
		all = append(all, secret)
		objects = append(objects, &secret)
	}
	client := withAPI(s, objects...)
	expired, lists := false, 0
	client.PrependReactor("list", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		lists++
		opts := action.(k8stesting.ListActionImpl).ListOptions
		if opts.Limit <= 0 {
			t.Errorf("listed without a limit")
		}
		from, _ := strconv.Atoi(opts.Continue)
		if from > 0 && !expired {
			expired = true
			return true, nil, apierrors.NewResourceExpired("the list expired")
		}
		to := min(from+2, len(all))
		list := &corev1.SecretList{Items: slices.Clone(all[from:to])}
		if to < len(all) {
			list.Continue = strconv.Itoa(to)
		}
		return true, list, nil
	})
	resp, err := rotationStep(context.Background(), s, stepRewriteEncrypted)
	if err != nil {
		t.Fatal(err)
	}
	if !expired || lists != 5 {
		t.Errorf("%d lists, want the first page, an expired second, and the three pages again", lists)
	}
	updated := map[string]int{}
	for _, a := range client.Actions() {
		if a.GetVerb() == "update" && a.GetResource().Resource == "secrets" {
			updated[a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name]++
		}
	}
	if resp.Rewritten != 5 || len(updated) != 5 {
		t.Errorf("rewrote %d secrets, updated %v, want each of the 5 once", resp.Rewritten, updated)
	}
	for name, n := range updated {
		if n != 1 {
			t.Errorf("%s updated %d times", name, n)
		}
	}
}

// TestRewriteEncryptedErrorsHoldNoData checks that a failed rewrite names the Secret and why,
// never what the API server echoed of it.
func TestRewriteEncryptedErrorsHoldNoData(t *testing.T) {
	s, _, _ := memberNode(t)
	client := withAPI(s, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "s0"}, Data: map[string][]byte{"k": []byte("hunter2")}})
	fail := apierrors.NewGenericServerResponse(500, "update", corev1.Resource("secrets"), "s0", "data.k: hunter2", 0, true)
	fail.ErrStatus.Reason = ""
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, fail })
	_, err := rotationStep(context.Background(), s, stepRewriteEncrypted)
	if err == nil || !strings.Contains(err.Error(), "ns/s0") || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v, want one naming ns/s0 and the HTTP status alone", err)
	}
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("connection reset by peer")
	})
	_, err = rotationStep(context.Background(), s, stepRewriteEncrypted)
	if err == nil || !strings.Contains(err.Error(), "connection reset by peer") {
		t.Errorf("err = %v, want one saying why", err)
	}
}

// TestRestartAddonsListsAfterTheWait checks that a workload chalkd applies while the step waits
// for kube-root-ca.crt is restarted too, and that one replaced by a workload chalkd did not apply
// after the last list is not.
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
		&appsv1.Deployment{ObjectMeta: meta("kube-system", "replaced", kapply.FieldManager), Status: ready},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lists := 0
	client.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		handled, list, err := k8stesting.ObjectReaction(client.Tracker())(action)
		lists++
		switch lists {
		case 1:
			// Applied during the wait, in a namespace not waited for yet.
			d := &appsv1.Deployment{ObjectMeta: meta("late", "addon", kapply.FieldManager), Status: ready}
			if err := client.Tracker().Add(d); err != nil {
				t.Error(err)
			}
		case 3:
			// Replaced after the last list by a workload of another manager.
			d := &appsv1.Deployment{ObjectMeta: meta("kube-system", "replaced", "kubectl"), Status: ready}
			if err := client.Tracker().Delete(appsv1.SchemeGroupVersion.WithResource("deployments"), "kube-system", "replaced"); err != nil {
				t.Error(err)
			}
			if err := client.Tracker().Add(d); err != nil {
				t.Error(err)
			}
		}
		return handled, list, err
	})
	resp, err := rotationStep(ctx, s, stepRestartAddons)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kube-system/Deployment/coredns", "late/Deployment/addon"}; !slices.Equal(resp.Restarted, want) {
		t.Errorf("restarted %v, want %v", resp.Restarted, want)
	}
	if d, _ := client.AppsV1().Deployments("kube-system").Get(ctx, "replaced", metav1.GetOptions{}); d.Spec.Template.Annotations[restartedAnnotation] != "" {
		t.Error("the replacement chalkd did not apply restarted")
	}
}

// TestRestartAddonsDoesNotWaitForWhatNeverRollsOut checks that workloads whose pods a restart does
// not replace are restarted and reported, but not waited for.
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
	resp, err := rotationStep(ctx, s, stepRestartAddons)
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

// startedPod is a pod of the namespace and name that started at start, nil for one not started
// yet, in the phase, with the volumes.
func startedPod(namespace, name string, start *time.Time, phase corev1.PodPhase, volumes ...corev1.Volume) *corev1.Pod {
	return pod(namespace, name, "", "", func(p *corev1.Pod) {
		p.Spec.Volumes, p.Status.Phase = volumes, phase
		if start != nil {
			p.Status.StartTime = &metav1.Time{Time: *start}
		}
	})
}

// kubeAPIAccess is the projected volume the API server gives a pod: a token that expires after
// the seconds, kube-root-ca.crt and the namespace.
func kubeAPIAccess(expirationSeconds int64) corev1.Volume {
	return corev1.Volume{Name: "kube-api-access", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
		{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: &expirationSeconds}},
		{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}}},
	}}}}
}

// TestPodsTrustCA lists the pods that run and mount kube-root-ca.crt, through kube-api-access or
// a volume of the ConfigMap, and started before the Kubernetes CA that issues was made.
func TestPodsTrustCA(t *testing.T) {
	s, _, _ := memberNode(t)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	ca, _, err := share.CA.Parse()
	if err != nil {
		t.Fatal(err)
	}
	made := pki.IssuedAt(ca)
	before, after := made.Add(-time.Minute), made.Add(time.Minute)
	rootCA := corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}}}}
	other := corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	withAPI(s,
		startedPod("b", "api-access", &before, corev1.PodRunning, kubeAPIAccess(3607)),
		startedPod("a", "root-ca", &before, corev1.PodRunning, rootCA),
		startedPod("a", "restarted", &after, corev1.PodRunning, kubeAPIAccess(3607)),
		startedPod("a", "no-ca", &before, corev1.PodRunning, other),
		startedPod("a", "done", &before, corev1.PodSucceeded, kubeAPIAccess(3607)),
		startedPod("a", "pending", nil, corev1.PodPending, kubeAPIAccess(3607)),
	)
	p, err := agentOf(s).PodsTrustCA(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Pods, []string{"a/root-ca", "b/api-access"}) {
		t.Errorf("pods that trust the old CA alone: %v", p.Pods)
	}
}

// TestTokens finds the pods that started before the switch whose kubelets renew their projected
// tokens after now, when the last of them is renewed, and the token Secrets created before the
// switch.
func TestTokens(t *testing.T) {
	s, _, _ := memberNode(t)
	switched := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	before := switched.Add(-time.Hour)
	secret := func(name string, created time.Time) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name, CreationTimestamp: metav1.Time{Time: created}}, Type: corev1.SecretTypeServiceAccountToken}
	}
	withAPI(s,
		// Renewed within 48 minutes of the switch, 80% of an hour; within 24 hours for a day-long
		// token rather than 80% of two days.
		startedPod("a", "hourly", &before, corev1.PodRunning, kubeAPIAccess(3600)),
		startedPod("a", "daily", &before, corev1.PodRunning, kubeAPIAccess(2*24*3600)),
		startedPod("a", "tokenless", &before, corev1.PodRunning),
		startedPod("a", "new", &switched, corev1.PodRunning, kubeAPIAccess(3600)),
		secret("old-token", before),
		secret("new-token", switched.Add(time.Minute)),
	)
	ctx := context.Background()
	tokens, err := agentOf(s).Tokens(ctx, switched, switched.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tokens.Pods, []string{"a/daily"}) || !tokens.RenewedBy.Equal(switched.Add(24*time.Hour)) || !slices.Equal(tokens.Secrets, []string{"a/old-token"}) {
		t.Errorf("an hour after the switch: %+v", tokens)
	}
	tokens, err = agentOf(s).Tokens(ctx, switched, switched.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tokens.Pods, []string{"a/daily", "a/hourly"}) || !tokens.RenewedBy.Equal(switched.Add(24*time.Hour)) {
		t.Errorf("a minute after the switch: %+v", tokens)
	}
}
