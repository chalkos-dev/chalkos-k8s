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

func podsTrustCA(ctx context.Context, client coreclient.PodsGetter, since time.Time) (PodsTrustCA, error) {
	pods, err := podsStartedBefore(ctx, client, since)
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

// tokenSecrets returns the names of the token Secrets created before the given time, or of all of
// them when before is nil. It keeps only the names while it pages through the list.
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

// podsStartedBefore lists the pods that started before t and have not ended, sorted by namespace
// and name.
func podsStartedBefore(ctx context.Context, client coreclient.PodsGetter, t time.Time) ([]corev1.Pod, error) {
	return runningPods(ctx, client, metav1.NamespaceAll, metav1.ListOptions{}, func(p corev1.Pod) bool {
		return p.Status.StartTime != nil && p.Status.StartTime.Time.Before(t)
	})
}

// runningPods lists the namespace's pods that opts selects, that have not ended and that keep
// accepts, sorted by namespace and name.
func runningPods(ctx context.Context, client coreclient.PodsGetter, namespace string, opts metav1.ListOptions, keep func(corev1.Pod) bool) ([]corev1.Pod, error) {
	var pods []corev1.Pod
	opts.Limit = 250
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		list, err := client.Pods(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, p := range list.Items {
			if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed && keep(p) {
				pods = append(pods, p)
			}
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

// rootCAConfigMap is the ConfigMap in every namespace in which the controller-manager publishes the
// Kubernetes CAs. A pod's kube-api-access volume projects it.
const rootCAConfigMap = "kube-root-ca.crt"

// mountsRootCA reports whether a pod mounts kube-root-ca.crt, either as a ConfigMap volume or
// through a projected volume such as kube-api-access.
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

// tokenRenewal returns the longest time the kubelet may take to renew the pod's projected
// service-account tokens after they were issued. This is 80% of the longest expirationSeconds, but
// at most 24 hours. It is zero for a pod without such a token.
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
