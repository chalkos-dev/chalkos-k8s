package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-systemd/v22/dbus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// restartedAnnotation is the annotation of a workload's pod template that restarting it for a
// rotation sets, as kubectl rollout restart sets its own.
const restartedAnnotation = "chalkos.dev/restarted-at"

// Restarted are the workloads RestartAddons restarted, as namespace/kind/name, and those of them
// it did not wait for, which update their pods only when they are deleted.
type Restarted struct {
	Restarted []string `json:"restarted"`
	NotWaited []string `json:"notWaited"`
}

// RestartAddons restarts the workloads of the cluster's add-ons once kube-root-ca.crt holds the
// control plane's CAs in their namespaces, as a pod reads its service account's CAs and tokens at
// start, and waits for their rollouts. The add-ons are those every control plane applied, its
// Addon documents' included. The node must be a control plane that is an etcd member.
func (a *Agent) RestartAddons(ctx context.Context) (Restarted, error) {
	k := a.k
	client, cp, err := k.apiClient(k.etcdMember)
	if err != nil {
		return Restarted{}, err
	}
	restarted, notWaited, err := k.restartAddons(ctx, client, cp.share.CABundle())
	return Restarted{Restarted: orEmpty(restarted), NotWaited: orEmpty(notWaited)}, err
}

// TokenSecrets lists the cluster's Secrets of type kubernetes.io/service-account-token, as
// namespace/name, which hold tokens nothing signs again after a rotation of the service-account
// key.
func (a *Agent) TokenSecrets(ctx context.Context) ([]string, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return nil, err
	}
	names, err := tokenSecrets(ctx, client)
	return orEmpty(names), err
}

// PodsTrustCA are the running pods, as namespace/name, that read their service account's CAs,
// kube-root-ca.crt, before a rotation of the Kubernetes CAs began: they trust the old Kubernetes
// CA alone and lose the API server at the finish, unless restarted.
type PodsTrustCA struct {
	Pods []string `json:"pods"`
}

// PodsTrustCA lists the cluster's running pods that mount kube-root-ca.crt and started before the
// Kubernetes CA that issues was made: after a rotation's switch, before the rotation began. A pod
// that started since reads the new CA beside the old one, as the add-ons restarted in the accept
// phase do.
func (a *Agent) PodsTrustCA(ctx context.Context) (PodsTrustCA, error) {
	client, cp, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return PodsTrustCA{}, err
	}
	ca, _, err := cp.share.CA.Parse()
	if err != nil {
		return PodsTrustCA{}, fmt.Errorf("the Kubernetes CA: %w", err)
	}
	pods, err := podsStartedBefore(ctx, client, pki.IssuedAt(ca))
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

// Tokens are the service-account tokens of the old key after a rotation's switch: the running
// pods, as namespace/name, whose projected tokens their kubelets may not have renewed yet, and
// RenewedBy, when the last of them is renewed; and the Secrets of type
// kubernetes.io/service-account-token created before the switch, which nothing signs again.
type Tokens struct {
	Pods      []string  `json:"pods"`
	RenewedBy time.Time `json:"renewedBy,omitzero"`
	Secrets   []string  `json:"secrets"`
}

// Tokens finds the tokens of the old service-account key at now, after the switch at switched. A
// kubelet renews a projected token once it is older than 80% of its expirationSeconds or than 24
// hours, so a pod that started before the switch holds a token of the new key at the latest that
// long after the switch.
func (a *Agent) Tokens(ctx context.Context, switched, now time.Time) (Tokens, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return Tokens{}, err
	}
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
	secrets, err := tokenSecretsOf(ctx, client)
	if err != nil {
		return Tokens{}, err
	}
	for _, s := range secrets {
		if s.CreationTimestamp.Time.Before(switched) {
			t.Secrets = append(t.Secrets, s.Namespace+"/"+s.Name)
		}
	}
	slices.Sort(t.Secrets)
	t.Pods, t.Secrets = orEmpty(t.Pods), orEmpty(t.Secrets)
	return t, nil
}

// Encrypted is how many objects of the encrypted resources etcd holds under each key name, and
// the name of the key the control plane encrypts with now.
type Encrypted struct {
	ByKey   map[string]uint64 `json:"byKey"`
	Current string            `json:"current"`
}

// Old is how many objects etcd holds under another key than the current one.
func (e Encrypted) Old() uint64 {
	var n uint64
	for key, count := range e.ByKey {
		if key != e.Current {
			n += count
		}
	}
	return n
}

// Encrypted counts the objects of the encrypted resources the node's etcd member holds by the
// name of the key each is encrypted with. The node must be an etcd member.
func (a *Agent) Encrypted(ctx context.Context) (Encrypted, error) {
	k := a.k
	cp, err := k.etcdMember()
	if err != nil {
		return Encrypted{}, err
	}
	byKey, err := k.countEncrypted(ctx, cp.cluster, cp.share)
	return Encrypted{ByKey: byKey, Current: cp.share.EncryptionKeyName}, err
}

// Reencrypt rewrites the objects of the encrypted resources, which the API server writes with the
// key it encrypts with now, and counts them by key again.
func (a *Agent) Reencrypt(ctx context.Context) (uint64, Encrypted, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return 0, Encrypted{}, err
	}
	rewritten, err := rewriteEncrypted(ctx, client)
	if err != nil {
		return rewritten, Encrypted{}, err
	}
	e, err := a.Encrypted(ctx)
	return rewritten, e, err
}

// RenewKubeletServing removes the kubelet's serving certificates and restarts the kubelet, which
// requests a new one, issued by the kubelet serving CA that issues now.
func (a *Agent) RenewKubeletServing(ctx context.Context) error {
	k := a.k
	files, err := filepath.Glob(filepath.Join(k.state.KubeletPKI, "kubelet-server-*.pem"))
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	if err := k.hooks.RestartKubelet(ctx); err != nil {
		return fmt.Errorf("restart the kubelet: %w", err)
	}
	log.Print("rotation: the kubelet requests a new serving certificate")
	return nil
}

// restartKubelet restarts kubelet.service through systemd's D-Bus API and waits for the job.
func restartKubelet(ctx context.Context) error {
	conn, err := dbus.NewSystemConnectionContext(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	done := make(chan string, 1)
	if _, err := conn.RestartUnitContext(ctx, "kubelet.service", "replace", done); err != nil {
		return err
	}
	select {
	case result := <-done:
		if result != "done" {
			return fmt.Errorf("the restart of kubelet.service ended %s", result)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// countEncrypted counts the objects of the encrypted resources the node's etcd member holds,
// by the name of the key each is encrypted with, which the API server writes before the
// ciphertext: k8s:enc:<provider>:v1:<name>:.
func (k *side) countEncrypted(ctx context.Context, c k8s.Cluster, share kpki.Secrets) (map[string]uint64, error) {
	cli, err := k.dialEtcd(c, share)
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	counts := map[string]uint64{}
	for _, resource := range kpki.EncryptedResources {
		byKey, err := etcd.CountByKey(ctx, cli, "/registry/"+resource+"/")
		if err != nil {
			return nil, err
		}
		for key, n := range byKey {
			counts[key] += n
		}
	}
	return counts, nil
}

// workload is a Deployment, DaemonSet or StatefulSet that chalkd applied.
type workload struct{ kind, namespace, name string }

func (w workload) String() string { return w.namespace + "/" + w.kind + "/" + w.name }

// restartAddons restarts the workloads chalkd applied once kube-root-ca.crt holds all of bundle's
// CAs in their namespaces, as a pod reads its service account's CAs at start, and waits for their
// rollouts. A workload that only updates its pods when they are deleted is restarted and returned
// in notWaited instead.
func (k *side) restartAddons(ctx context.Context, client kubernetes.Interface, bundle string) (restarted, notWaited []string, err error) {
	want, err := pki.Fingerprints(bundle)
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(want)
	// The workloads are listed again after each wait, until a list names no namespace not waited
	// for, so one applied during a wait is restarted too.
	waited := map[string]bool{}
	var workloads []workload
	for {
		if workloads, err = appliedWorkloads(ctx, client); err != nil {
			return nil, nil, err
		}
		more := false
		for _, w := range workloads {
			if waited[w.namespace] {
				continue
			}
			waited[w.namespace], more = true, true
			if err := poll.UntilDone(ctx, "kube-root-ca.crt of "+w.namespace+" to hold the Kubernetes CAs", k.timing.Poll, func(ctx context.Context) error {
				return rootCAHolds(ctx, client, w.namespace, want)
			}); err != nil {
				return nil, nil, err
			}
		}
		if !more {
			break
		}
	}
	patch := fmt.Appendf(nil, `{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`, restartedAnnotation, time.Now().UTC().Format(time.RFC3339))
	var rollouts []workload
	for _, w := range workloads {
		// A workload replaced since the list by one chalkd did not apply is not an add-on.
		if ok, err := stillApplied(ctx, client, w); err != nil {
			return restarted, notWaited, fmt.Errorf("read %s: %w", w, err)
		} else if !ok {
			log.Printf("rotation: %s is gone or no longer applied by chalkd; not restarted", w)
			continue
		}
		apps := client.AppsV1()
		var rollsOut bool
		var err error
		switch w.kind {
		case "Deployment":
			var d *appsv1.Deployment
			if d, err = apps.Deployments(w.namespace).Patch(ctx, w.name, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err == nil {
				rollsOut = !d.Spec.Paused
			}
		case "DaemonSet":
			var d *appsv1.DaemonSet
			if d, err = apps.DaemonSets(w.namespace).Patch(ctx, w.name, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err == nil {
				rollsOut = d.Spec.UpdateStrategy.Type != appsv1.OnDeleteDaemonSetStrategyType
			}
		case "StatefulSet":
			var s *appsv1.StatefulSet
			if s, err = apps.StatefulSets(w.namespace).Patch(ctx, w.name, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err == nil {
				u := s.Spec.UpdateStrategy
				rollsOut = u.Type != appsv1.OnDeleteStatefulSetStrategyType && (u.RollingUpdate == nil || u.RollingUpdate.Partition == nil || *u.RollingUpdate.Partition == 0)
			}
		}
		if err != nil {
			return restarted, notWaited, fmt.Errorf("restart %s: %w", w, err)
		}
		log.Printf("rotation: restarted %s", w)
		restarted = append(restarted, w.String())
		if rollsOut {
			rollouts = append(rollouts, w)
		} else {
			notWaited = append(notWaited, w.String())
		}
	}
	for _, w := range rollouts {
		if err := poll.UntilDone(ctx, w.String()+" to roll out", k.timing.Poll, func(ctx context.Context) error { return rolledOut(ctx, client, w) }); err != nil {
			return restarted, notWaited, err
		}
	}
	return restarted, notWaited, nil
}

// stillApplied reports whether the workload exists and chalkd applied it.
func stillApplied(ctx context.Context, client kubernetes.Interface, w workload) (bool, error) {
	apps := client.AppsV1()
	var meta metav1.ObjectMeta
	var err error
	switch w.kind {
	case "Deployment":
		var d *appsv1.Deployment
		if d, err = apps.Deployments(w.namespace).Get(ctx, w.name, metav1.GetOptions{}); err == nil {
			meta = d.ObjectMeta
		}
	case "DaemonSet":
		var d *appsv1.DaemonSet
		if d, err = apps.DaemonSets(w.namespace).Get(ctx, w.name, metav1.GetOptions{}); err == nil {
			meta = d.ObjectMeta
		}
	case "StatefulSet":
		var st *appsv1.StatefulSet
		if st, err = apps.StatefulSets(w.namespace).Get(ctx, w.name, metav1.GetOptions{}); err == nil {
			meta = st.ObjectMeta
		}
	}
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil && appliedByChalkd(meta), err
}

// appliedByChalkd reports whether chalkd applied the object.
func appliedByChalkd(meta metav1.ObjectMeta) bool {
	return slices.ContainsFunc(meta.ManagedFields, func(f metav1.ManagedFieldsEntry) bool {
		return f.Manager == kapply.FieldManager && f.Operation == metav1.ManagedFieldsOperationApply
	})
}

// appliedWorkloads lists the Deployments, DaemonSets and StatefulSets that chalkd applied, each
// kind in namespace and name order: chalkos's add-ons and the objects of the Addon documents of
// every control plane, which may differ from one control plane to another.
func appliedWorkloads(ctx context.Context, client kubernetes.Interface) ([]workload, error) {
	apps := client.AppsV1()
	var workloads []workload
	// add adds a kind's workloads that chalkd applied, in namespace and name order.
	add := func(kind string, metas []metav1.ObjectMeta) {
		start := len(workloads)
		for _, m := range metas {
			if appliedByChalkd(m) {
				workloads = append(workloads, workload{kind, m.Namespace, m.Name})
			}
		}
		slices.SortFunc(workloads[start:], func(a, b workload) int {
			return cmp.Or(strings.Compare(a.namespace, b.namespace), strings.Compare(a.name, b.name))
		})
	}
	deployments, err := apps.Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var metas []metav1.ObjectMeta
	for _, d := range deployments.Items {
		metas = append(metas, d.ObjectMeta)
	}
	add("Deployment", metas)
	daemonSets, err := apps.DaemonSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	metas = nil
	for _, d := range daemonSets.Items {
		metas = append(metas, d.ObjectMeta)
	}
	add("DaemonSet", metas)
	statefulSets, err := apps.StatefulSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	metas = nil
	for _, s := range statefulSets.Items {
		metas = append(metas, s.ObjectMeta)
	}
	add("StatefulSet", metas)
	return workloads, nil
}

// rootCAHolds checks that a namespace's kube-root-ca.crt holds the CAs of the fingerprints, which
// the controller-manager publishes from the CAs it trusts.
func rootCAHolds(ctx context.Context, client kubernetes.Interface, namespace string, want []string) error {
	cm, err := client.CoreV1().ConfigMaps(namespace).Get(ctx, rootCAConfigMap, metav1.GetOptions{})
	if err != nil {
		return err
	}
	got, err := pki.Fingerprints(cm.Data["ca.crt"])
	if err != nil {
		return err
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("it holds %s, not the %d the control plane trusts", strs.Count(len(got), "CA certificate"), len(want))
	}
	return nil
}

// rolledOut checks that every pod of a workload runs its current template.
func rolledOut(ctx context.Context, client kubernetes.Interface, w workload) error {
	apps := client.AppsV1()
	switch w.kind {
	case "Deployment":
		d, err := apps.Deployments(w.namespace).Get(ctx, w.name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		st, want := d.Status, replicas(d.Spec.Replicas)
		if st.ObservedGeneration < d.Generation || st.UpdatedReplicas != want || st.AvailableReplicas != want || st.Replicas != want {
			return fmt.Errorf("%d of %d pods updated, %d available and %d in all", st.UpdatedReplicas, want, st.AvailableReplicas, st.Replicas)
		}
	case "DaemonSet":
		d, err := apps.DaemonSets(w.namespace).Get(ctx, w.name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		st := d.Status
		if st.ObservedGeneration < d.Generation || st.UpdatedNumberScheduled != st.DesiredNumberScheduled || st.NumberAvailable != st.DesiredNumberScheduled {
			return fmt.Errorf("%d of %d pods updated and %d available", st.UpdatedNumberScheduled, st.DesiredNumberScheduled, st.NumberAvailable)
		}
	case "StatefulSet":
		s, err := apps.StatefulSets(w.namespace).Get(ctx, w.name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		st, want := s.Status, replicas(s.Spec.Replicas)
		if st.ObservedGeneration < s.Generation || st.UpdatedReplicas != want || st.ReadyReplicas != want || st.CurrentRevision != st.UpdateRevision {
			return fmt.Errorf("%d of %d pods updated and %d ready", st.UpdatedReplicas, want, st.ReadyReplicas)
		}
	}
	return nil
}

// replicas is a workload's replica count, which is one when the specification sets none.
func replicas(n *int32) int32 {
	if n == nil {
		return 1
	}
	return *n
}

// tokenSecrets lists the Secrets of type kubernetes.io/service-account-token by namespace and
// name.
func tokenSecrets(ctx context.Context, client kubernetes.Interface) ([]string, error) {
	secrets, err := tokenSecretsOf(ctx, client)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range secrets {
		names = append(names, s.Namespace+"/"+s.Name)
	}
	slices.Sort(names)
	return names, nil
}

// tokenSecretsOf lists the Secrets of type kubernetes.io/service-account-token.
func tokenSecretsOf(ctx context.Context, client kubernetes.Interface) ([]corev1.Secret, error) {
	var secrets []corev1.Secret
	opts := metav1.ListOptions{FieldSelector: "type=" + string(corev1.SecretTypeServiceAccountToken), Limit: 250}
	for {
		list, err := client.CoreV1().Secrets(metav1.NamespaceAll).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, s := range list.Items {
			if s.Type == corev1.SecretTypeServiceAccountToken {
				secrets = append(secrets, s)
			}
		}
		if list.Continue == "" {
			return secrets, nil
		}
		opts.Continue = list.Continue
	}
}

// podsStartedBefore lists the pods that have not ended and whose kubelet started them before t, in
// namespace and name order.
func podsStartedBefore(ctx context.Context, client kubernetes.Interface, t time.Time) ([]corev1.Pod, error) {
	var pods []corev1.Pod
	opts := metav1.ListOptions{Limit: 250}
	for {
		list, err := client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, opts)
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

// rewriteRestarts bounds how often the rewrite starts over when the list it pages through
// expired, as one does once etcd compacted the revision the list began at.
const rewriteRestarts = 3

// rewriteEncrypted updates every object of the resources the API server encrypts without
// changing it. The API server writes an object it read with another key than its first, or
// unencrypted, even when nothing changed, so it ends up encrypted with the first key.
func rewriteEncrypted(ctx context.Context, client kubernetes.Interface) (uint64, error) {
	var rewritten uint64
	for _, resource := range kpki.EncryptedResources {
		if resource != "secrets" {
			return rewritten, fmt.Errorf("the agent rewrites secrets alone, not %s", resource)
		}
		// done holds the Secrets rewritten or gone, which a list that starts over skips.
		done := map[string]bool{}
		restarts := 0
		opts := metav1.ListOptions{Limit: 250}
		for {
			list, err := client.CoreV1().Secrets(metav1.NamespaceAll).List(ctx, opts)
			if opts.Continue != "" && (apierrors.IsResourceExpired(err) || apierrors.IsGone(err)) && restarts < rewriteRestarts {
				restarts++
				log.Printf("rotation: the list of secrets expired; listing them again, skipping the %d done", len(done))
				opts.Continue = ""
				continue
			}
			if err != nil {
				return rewritten, err
			}
			for i := range list.Items {
				secret := &list.Items[i]
				id := secret.Namespace + "/" + secret.Name
				if done[id] {
					continue
				}
				err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
					_, err := client.CoreV1().Secrets(secret.Namespace).Update(ctx, secret, metav1.UpdateOptions{})
					if apierrors.IsConflict(err) {
						fresh, gerr := client.CoreV1().Secrets(secret.Namespace).Get(ctx, secret.Name, metav1.GetOptions{})
						if gerr != nil {
							return gerr
						}
						secret = fresh
					}
					return err
				})
				switch {
				case apierrors.IsNotFound(err):
					// Deleted since it was listed: nothing of it is left to rewrite.
					done[id] = true
				case err != nil:
					return rewritten, fmt.Errorf("rewrite the secret %s: %s", id, whyNot(err))
				default:
					done[id] = true
					rewritten++
				}
			}
			if list.Continue == "" {
				break
			}
			opts.Continue = list.Continue
		}
	}
	log.Printf("rotation: rewrote %s", strs.Count(rewritten, "encrypted object"))
	return rewritten, nil
}

// whyNot says why the API server refused a request about a Secret: the reason of its status,
// else its HTTP status, without its message, which may echo the Secret's data; or the error of a
// request that never got an answer, which holds no data.
func whyNot(err error) string {
	if reason := apierrors.ReasonForError(err); reason != metav1.StatusReasonUnknown {
		return string(reason)
	}
	if status, ok := err.(apierrors.APIStatus); ok || errors.As(err, &status) {
		return fmt.Sprintf("HTTP %d", status.Status().Code)
	}
	return err.Error()
}
