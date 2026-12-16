package agent

import (
	"context"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

func podsTrustCA(ctx context.Context, client coreclient.PodsGetter, issued time.Time) (PodsTrustCA, error) {
	pods, err := podsStartedBefore(ctx, client, issued)
	if err != nil {
		return PodsTrustCA{}, err
	}
	var names []string
	for _, p := range pods {
		if mountsRootCA(p) {
			names = append(names, p.Namespace+"/"+p.Name)
		}
	}
	return PodsTrustCA{Pods: orEmpty(names)}, nil
}

func observeTokens(ctx context.Context, client coreclient.CoreV1Interface, switched, now time.Time) (Tokens, error) {
	pods, err := podsStartedBefore(ctx, client, switched)
	if err != nil {
		return Tokens{}, err
	}
	var t Tokens
	for _, p := range pods {
		renewed := switched.Add(tokenRenewal(p))
		if renewed.After(now) {
			t.Pods = append(t.Pods, p.Namespace+"/"+p.Name)
			if renewed.After(t.RenewedBy) {
				t.RenewedBy = renewed
			}
		}
	}
	t.Secrets, err = tokenSecrets(ctx, client, &switched)
	if err != nil {
		return Tokens{}, err
	}
	t.Pods = orEmpty(t.Pods)
	return t, nil
}

// Collect only names across pages. A nil cutoff includes all token Secrets.
func tokenSecrets(ctx context.Context, client coreclient.SecretsGetter, before *time.Time) ([]string, error) {
	names := []string{}
	opts := metav1.ListOptions{FieldSelector: "type=" + string(corev1.SecretTypeServiceAccountToken), Limit: 250}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		list, err := client.Secrets(metav1.NamespaceAll).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, s := range list.Items {
			if s.Type == corev1.SecretTypeServiceAccountToken && (before == nil || s.CreationTimestamp.Time.Before(*before)) {
				names = append(names, s.Namespace+"/"+s.Name)
			}
		}
		if list.Continue == "" {
			slices.Sort(names)
			return names, nil
		}
		opts.Continue = list.Continue
	}
}

// podsStartedBefore lists the pods that have not ended and whose kubelet started them before t, in
// namespace and name order.
func podsStartedBefore(ctx context.Context, client coreclient.PodsGetter, t time.Time) ([]corev1.Pod, error) {
	var pods []corev1.Pod
	opts := metav1.ListOptions{Limit: 250}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		list, err := client.Pods(metav1.NamespaceAll).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, p := range list.Items {
			if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed || p.Status.StartTime == nil || !p.Status.StartTime.Time.Before(t) {
				continue
			}
			pods = append(pods, p)
		}
		if list.Continue == "" {
			break
		}
		opts.Continue = list.Continue
	}
	slices.SortFunc(pods, func(a, b corev1.Pod) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	return pods, nil
}

// rootCAConfigMap is the ConfigMap the controller-manager publishes the Kubernetes CAs in, which
// every namespace holds and a pod's kube-api-access volume projects.
const rootCAConfigMap = "kube-root-ca.crt"

// mountsRootCA reports whether a pod mounts kube-root-ca.crt, through a projected volume such as
// kube-api-access or a volume of the ConfigMap.
func mountsRootCA(p corev1.Pod) bool {
	for _, v := range p.Spec.Volumes {
		if v.ConfigMap != nil && v.ConfigMap.Name == rootCAConfigMap {
			return true
		}
		if v.Projected != nil && slices.ContainsFunc(v.Projected.Sources, func(s corev1.VolumeProjection) bool {
			return s.ConfigMap != nil && s.ConfigMap.Name == rootCAConfigMap
		}) {
			return true
		}
	}
	return false
}

// tokenRenewal is how long after a token is issued the kubelet renews the pod's projected
// service-account tokens at the latest: 80% of the longest expirationSeconds, at most 24 hours;
// zero for a pod without one.
func tokenRenewal(p corev1.Pod) time.Duration {
	var renewal time.Duration
	for _, v := range p.Spec.Volumes {
		if v.Projected == nil {
			continue
		}
		for _, s := range v.Projected.Sources {
			if s.ServiceAccountToken == nil {
				continue
			}
			ttl := time.Hour
			if e := s.ServiceAccountToken.ExpirationSeconds; e != nil {
				ttl = time.Duration(*e) * time.Second
			}
			renewal = max(renewal, min(ttl*8/10, 24*time.Hour))
		}
	}
	return renewal
}
