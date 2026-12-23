package agent

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/chalkos-dev/chalkos/pkg/pki"
)

func TestListTokenSecrets(t *testing.T) {
	s, _, _ := memberNode(t)
	withAPI(s,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "legacy"}, Type: corev1.SecretTypeServiceAccountToken},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "legacy"}, Type: corev1.SecretTypeServiceAccountToken},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "opaque"}, Type: corev1.SecretTypeOpaque},
	)
	resp, err := agentOf(s).TokenSecrets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resp, []string{"a/legacy", "b/legacy"}) {
		t.Errorf("token secrets %v", resp)
	}
}

// startedPod returns a pod with the volumes that started at start. A nil start means that it has
// not started yet.
func startedPod(namespace, name string, start *time.Time, phase corev1.PodPhase, volumes ...corev1.Volume) *corev1.Pod {
	return pod(namespace, name, "", "", func(p *corev1.Pod) {
		p.Spec.Volumes, p.Status.Phase = volumes, phase
		if start != nil {
			p.Status.StartTime = &metav1.Time{Time: *start}
		}
	})
}

// kubeAPIAccess returns the projected volume the API server gives a pod: kube-root-ca.crt, the
// namespace, and a token that expires after expirationSeconds.
func kubeAPIAccess(expirationSeconds int64) corev1.Volume {
	return corev1.Volume{Name: "kube-api-access", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
		{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: &expirationSeconds}},
		{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}}},
	}}}}
}

// TestPodsTrustCA checks that the list has the running pods that mount kube-root-ca.crt, through
// kube-api-access or a ConfigMap volume, and started before every node had applied the accept phase.
// Without that time, it has those that started before the issuing Kubernetes CA was made.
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
	accepted := made.Add(10 * time.Minute)
	before, between, after := made.Add(-time.Minute), made.Add(time.Minute), accepted.Add(time.Minute)
	rootCA := corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"}}}}
	other := corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	withAPI(s,
		startedPod("b", "api-access", &before, corev1.PodRunning, kubeAPIAccess(3607)),
		startedPod("a", "root-ca", &before, corev1.PodRunning, rootCA),
		startedPod("a", "during-the-accept", &between, corev1.PodRunning, kubeAPIAccess(3607)),
		startedPod("a", "restarted", &after, corev1.PodRunning, kubeAPIAccess(3607)),
		startedPod("a", "no-ca", &before, corev1.PodRunning, other),
		startedPod("a", "done", &before, corev1.PodSucceeded, kubeAPIAccess(3607)),
		startedPod("a", "pending", nil, corev1.PodPending, kubeAPIAccess(3607)),
	)
	for name, tc := range map[string]struct {
		accepted time.Time
		want     []string
	}{
		"accept recorded":     {accepted, []string{"a/during-the-accept", "a/root-ca", "b/api-access"}},
		"accept not recorded": {time.Time{}, []string{"a/root-ca", "b/api-access"}},
	} {
		p, err := agentOf(s).PodsTrustCA(context.Background(), tc.accepted)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.Pods, tc.want) {
			t.Errorf("%s: pods that trust the old CA alone: %v, want %v", name, p.Pods, tc.want)
		}
	}
}

// TestTokens checks which pods from before the switch still wait for new projected tokens, when the
// last of these is renewed, and which token Secrets were created before the switch.
func TestTokens(t *testing.T) {
	s, _, _ := memberNode(t)
	switched := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	before := switched.Add(-time.Hour)
	secret := func(name string, created time.Time) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name, CreationTimestamp: metav1.Time{Time: created}}, Type: corev1.SecretTypeServiceAccountToken}
	}
	withAPI(s,
		// An hour-long token is renewed within 48 minutes of the switch, which is 80% of an hour. A
		// two-day token is renewed within 24 hours, not 80% of two days.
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

func TestTokenRenewalBoundary(t *testing.T) {
	switched := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	before := switched.Add(-time.Hour)
	client := fake.NewClientset(startedPod("ns", "app", &before, corev1.PodRunning, kubeAPIAccess(3600)))
	deadline := switched.Add(48 * time.Minute)
	pending, err := observeTokens(t.Context(), client.CoreV1(), switched, deadline.Add(-time.Nanosecond))
	if err != nil || !slices.Equal(pending.Pods, []string{"ns/app"}) || !pending.RenewedBy.Equal(deadline) {
		t.Fatalf("before renewal: %+v, %v", pending, err)
	}
	ready, err := observeTokens(t.Context(), client.CoreV1(), switched, deadline)
	if err != nil || ready.Pods == nil || len(ready.Pods) != 0 || !ready.RenewedBy.IsZero() {
		t.Fatalf("at renewal: %+v, %v", ready, err)
	}
}

func TestTrustAfterInterruptedList(t *testing.T) {
	issued := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	before := issued.Add(-time.Minute)
	client := fake.NewClientset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lists := 0
	client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		lists++
		if lists == 1 {
			cancel()
			return true, &corev1.PodList{ListMeta: metav1.ListMeta{Continue: "more"}}, nil
		}
		return false, nil, nil
	})
	if got, err := podsTrustCA(ctx, client.CoreV1(), issued); !errors.Is(err, context.Canceled) || got.Pods != nil || lists != 1 {
		t.Fatalf("interrupted list: %+v, %v, %d calls", got, err, lists)
	}
	pods := client.CoreV1().Pods("ns")
	if _, err := pods.Create(t.Context(), startedPod("ns", "old", &before, corev1.PodRunning, kubeAPIAccess(3600)), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	stale, err := podsTrustCA(t.Context(), client.CoreV1(), issued)
	if err != nil || !slices.Equal(stale.Pods, []string{"ns/old"}) {
		t.Fatalf("stale: %+v, %v", stale, err)
	}
	if err := pods.Delete(t.Context(), "old", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pods.Create(t.Context(), startedPod("ns", "new", &issued, corev1.PodRunning, kubeAPIAccess(3600)), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ready, err := podsTrustCA(t.Context(), client.CoreV1(), issued)
	if err != nil || ready.Pods == nil || len(ready.Pods) != 0 {
		t.Fatalf("after restart: %+v, %v", ready, err)
	}
}
