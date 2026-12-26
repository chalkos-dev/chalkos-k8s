package agent

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
)

// restartedAnnotation is set on a workload's pod template to restart it for a rotation, like the
// annotation of kubectl rollout restart.
const restartedAnnotation = "chalkos.dev/restarted-at"

// rootCAsAnnotation is set together with restartedAnnotation. It has the digest of the Kubernetes CAs
// that kube-root-ca.crt had at the restart, so a later check sees which CAs the pods read.
const rootCAsAnnotation = "chalkos.dev/root-cas"

// replaceLabel marks the pods that a restart has to replace. They get it before the restart changes
// their controller's pod template, and keep it until they end. So a later attempt on any control
// plane still finds them if the controller was deleted and left its pods behind. The pods that
// replace them do not have it.
const replaceLabel = "chalkos.dev/replace"

// workload is a Deployment, DaemonSet or StatefulSet that chalkd applied.
type workload struct {
	kind, namespace, name string
	uid                   types.UID
	// restartedAt and rootCAs are its pod template's restartedAnnotation and rootCAsAnnotation.
	restartedAt, rootCAs string
	// rollsOut says whether the controller replaces all pods on its own when the template changes.
	rollsOut bool
	// resourceVersion is the version of the object that was read.
	resourceVersion string
}

func newWorkload(kind string, m metav1.ObjectMeta, template corev1.PodTemplateSpec, rollsOut bool) workload {
	return workload{kind: kind, namespace: m.Namespace, name: m.Name, uid: m.UID, rollsOut: rollsOut, resourceVersion: m.ResourceVersion,
		restartedAt: template.Annotations[restartedAnnotation], rootCAs: template.Annotations[rootCAsAnnotation]}
}

func ofDeployment(d *appsv1.Deployment) workload {
	return newWorkload("Deployment", d.ObjectMeta, d.Spec.Template, !d.Spec.Paused)
}

func ofDaemonSet(d *appsv1.DaemonSet) workload {
	return newWorkload("DaemonSet", d.ObjectMeta, d.Spec.Template, d.Spec.UpdateStrategy.Type != appsv1.OnDeleteDaemonSetStrategyType)
}

func ofStatefulSet(s *appsv1.StatefulSet) workload {
	u := s.Spec.UpdateStrategy
	return newWorkload("StatefulSet", s.ObjectMeta, s.Spec.Template,
		u.Type != appsv1.OnDeleteStatefulSetStrategyType && (u.RollingUpdate == nil || u.RollingUpdate.Partition == nil || *u.RollingUpdate.Partition == 0))
}

// identity returns the workload without what may change, to compare it across lists.
func (w workload) identity() workload {
	return workload{kind: w.kind, namespace: w.namespace, name: w.name, uid: w.uid}
}

func (w workload) verify(m metav1.ObjectMeta) error {
	if m.UID != w.uid {
		return fmt.Errorf("%s was replaced during rotation", w)
	}
	if m.DeletionTimestamp != nil {
		return fmt.Errorf("%s is being deleted during rotation", w)
	}
	return nil
}

func (w workload) String() string { return w.namespace + "/" + w.kind + "/" + w.name }

type addonRollout struct {
	apps     appsclient.AppsV1Interface
	core     coreclient.CoreV1Interface
	interval time.Duration
	now      func() time.Time
}

// restart restarts the workloads chalkd applied and waits until their old pods are replaced. A pod
// reads its service account's CAs at start, so it first waits until kube-root-ca.crt has all of
// bundle's CAs in their namespaces. A restart that an earlier attempt began goes on while it still
// has marked pods to replace, and otherwise begins again. A workload that updates its pods only
// when they are deleted is restarted too, but returned in notWaited.
func (r addonRollout) restart(ctx context.Context, bundle string) (restarted, notWaited []string, err error) {
	cas, err := rootCAsDigest(bundle)
	if err != nil {
		return nil, nil, err
	}
	workloads, pods, err := r.discover(ctx, bundle, cas)
	if err != nil {
		return nil, nil, err
	}
	// With whole seconds, a second restart within one second would not change the templates.
	stamp := r.now().UTC().Format(time.RFC3339Nano)
	var rollouts []workload
	for _, w := range workloads {
		// The controller's status changes the object often, so a conflict alone does not end the
		// attempt.
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current, err := r.unchanged(ctx, w)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if w.restarting(pods[w.uid], cas) {
				log.Printf("rotation: %s still restarts", w)
				return nil
			}
			// The UID and the version bind the patch to the object that was checked.
			patch := fmt.Appendf(nil, `{"metadata":{"uid":%q,"resourceVersion":%q},"spec":{"template":{"metadata":{"annotations":{%q:%q,%q:%q}}}}}`,
				w.uid, current.resourceVersion, restartedAnnotation, stamp, rootCAsAnnotation, cas)
			if err := patchWorkload(ctx, r.apps, w, patch); err != nil {
				return err
			}
			log.Printf("rotation: restarted %s", w)
			return nil
		}); err != nil {
			return restarted, notWaited, fmt.Errorf("restart %s: %w", w, err)
		}
		restarted = append(restarted, w.String())
		if w.rollsOut {
			rollouts = append(rollouts, w)
		} else {
			notWaited = append(notWaited, w.String())
		}
	}
	for _, w := range rollouts {
		if err := poll.UntilDone(ctx, w.String()+" to roll out", r.interval, func(ctx context.Context) error {
			err := rolledOut(ctx, r.apps, w)
			// A deleted controller can leave its pods running with old credentials.
			if apierrors.IsNotFound(err) {
				return poll.Permanent{Err: fmt.Errorf("cannot verify rollout of %s: %w", w, err)}
			}
			return err
		}); err != nil {
			return restarted, notWaited, err
		}
	}
	err = poll.UntilDone(ctx, "the add-ons' old pods to end", r.interval, func(ctx context.Context) error {
		left, err := podsToReplace(ctx, r.core)
		if err != nil {
			return err
		}
		if len(left) > 0 {
			return fmt.Errorf("%s left: %s", strs.Count(len(left), "pod"), podNames(left))
		}
		return nil
	})
	return restarted, notWaited, err
}

// restarting reports whether the workload's controller already replaces every marked pod in pods,
// because an earlier attempt changed its template for the CAs with the digest cas. None of these
// pods then runs the template. Another change would make the controller begin again, so a rollout
// that takes longer than an attempt to replace these pods would never end.
//
// It is false once no marked pod is left, even if the new pods are not Ready yet. This is common
// for a DaemonSet, which ends an old pod before it starts the new one. The digest does not tell
// such a rollout from a rotation of the service-account key that has yet to restart the workload.
func (w workload) restarting(pods []corev1.Pod, cas string) bool {
	marked := 0
	for _, p := range pods {
		if p.Labels[replaceLabel] == "" {
			continue
		}
		if w.runsTemplate(p) {
			return false
		}
		marked++
	}
	return marked > 0 && w.rootCAs == cas
}

// runsTemplate reports whether the workload's pod p was made from its template since its last
// restart.
func (w workload) runsTemplate(p corev1.Pod) bool {
	return p.Annotations[restartedAnnotation] == w.restartedAt
}

// mayHoldOldCredentials reports whether a restart has to replace the pod. A pod without a node has
// not read any CAs or token yet and gets the current ones when it starts. Waiting for its end could
// also take for ever: a Deployment may keep its old pod until a new one is available, and if no
// node takes the old one, none may take the new one either.
func mayHoldOldCredentials(p corev1.Pod) bool {
	return p.DeletionTimestamp == nil && p.Spec.NodeName != ""
}

// podsToReplace lists the marked pods that still run. A pod being deleted does not count, because
// the kubelet of a lost node never confirms its end.
func podsToReplace(ctx context.Context, client coreclient.PodsGetter) ([]corev1.Pod, error) {
	return runningPods(ctx, client, metav1.NamespaceAll, metav1.ListOptions{LabelSelector: replaceLabel}, mayHoldOldCredentials)
}

// podNames returns the pods as a list of namespace/name.
func podNames(pods []corev1.Pod) string {
	names := make([]string, len(pods))
	for i, p := range pods {
		names[i] = p.Namespace + "/" + p.Name
	}
	return strings.Join(names, ", ")
}

// podsOf returns the pods that a restart of the workloads has to replace, by the UID of their
// workload. It leaves out the workloads that do not replace their pods on their own. It follows the
// controller references, because pods of other workloads may have the same labels. A Deployment
// controls its pods through its ReplicaSets.
func (r addonRollout) podsOf(ctx context.Context, workloads []workload) (map[types.UID][]corev1.Pod, error) {
	// workloadByController has a workload's UID by the UID of the object that controls its pods.
	workloadByController := map[types.UID]types.UID{}
	namespaces := map[string]bool{}
	for _, w := range workloads {
		if w.rollsOut {
			workloadByController[w.uid], namespaces[w.namespace] = w.uid, true
		}
	}
	workloadOf := func(object metav1.Object) (types.UID, bool) {
		controller := metav1.GetControllerOf(object)
		if controller == nil {
			return "", false
		}
		uid, ok := workloadByController[controller.UID]
		return uid, ok
	}
	pods := map[types.UID][]corev1.Pod{}
	for _, namespace := range slices.Sorted(maps.Keys(namespaces)) {
		replicaSets, err := r.apps.ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for _, s := range replicaSets.Items {
			if uid, ok := workloadOf(&s); ok {
				workloadByController[s.UID] = uid
			}
		}
		running, err := runningPods(ctx, r.core, namespace, metav1.ListOptions{}, mayHoldOldCredentials)
		if err != nil {
			return nil, err
		}
		for _, p := range running {
			if uid, ok := workloadOf(&p); ok {
				pods[uid] = append(pods[uid], p)
			}
		}
	}
	return pods, nil
}

// abandoned returns an error while marked pods run that are not in pods, the result of podsOf. An
// earlier attempt marked them, and their controller is gone or no longer replaces them.
func (r addonRollout) abandoned(ctx context.Context, pods map[types.UID][]corev1.Pod) error {
	left, err := podsToReplace(ctx, r.core)
	if err != nil {
		return err
	}
	replaced := map[types.UID]bool{}
	for _, ofWorkload := range pods {
		for _, p := range ofWorkload {
			replaced[p.UID] = true
		}
	}
	left = slices.DeleteFunc(left, func(p corev1.Pod) bool { return replaced[p.UID] })
	if len(left) > 0 {
		return fmt.Errorf("delete these pods, which may hold old CAs or tokens and which no add-on replaces any more: %s", podNames(left))
	}
	return nil
}

// mark labels the workloads' pods in pods, which a restart has to replace. It leaves out the
// workloads that already restart, whose other pods are new.
//
// It begins with the pods that run the current template, which only another restart replaces. While
// one of them is marked, restarting is false, so if an attempt ends before every pod is marked, the
// next one marks the rest and restarts the workload. In the other order, a marked pod of an older
// template alone would look like a restart that began, because a rotation of the service-account
// key does not change the digest.
func (r addonRollout) mark(ctx context.Context, workloads []workload, pods map[types.UID][]corev1.Pod, cas string) error {
	for _, w := range workloads {
		if w.restarting(pods[w.uid], cas) {
			continue
		}
		var current, older []corev1.Pod
		for _, p := range pods[w.uid] {
			if w.runsTemplate(p) {
				current = append(current, p)
			} else {
				older = append(older, p)
			}
		}
		for _, p := range append(current, older...) {
			if p.Labels[replaceLabel] != "" {
				continue
			}
			// The UID binds the patch to the pod that was listed, even if the name is reused.
			patch := fmt.Appendf(nil, `{"metadata":{"uid":%q,"labels":{%q:"true"}}}`, p.UID, replaceLabel)
			_, err := r.core.Pods(p.Namespace).Patch(ctx, p.Name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
			// The pod is gone, or a new one has its name.
			if err != nil && !apierrors.IsNotFound(err) && !refusedUID(err) {
				return fmt.Errorf("mark the pod %s/%s: %w", p.Namespace, p.Name, err)
			}
		}
	}
	return nil
}

// refusedUID reports whether the API server refused a patch because the object of that name has
// another UID. It checks the field, because an admission policy may refuse with the same reason.
func refusedUID(err error) bool {
	status, ok := errors.AsType[*apierrors.StatusError](err)
	return ok && apierrors.IsInvalid(err) && status.ErrStatus.Details != nil &&
		slices.ContainsFunc(status.ErrStatus.Details.Causes, func(c metav1.StatusCause) bool { return c.Field == "metadata.uid" })
}

// discover waits for trust in every add-on namespace before anything restarts. It marks the pods to
// replace and returns the workloads with the pods that podsOf found.
func (r addonRollout) discover(ctx context.Context, bundle, cas string) ([]workload, map[types.UID][]corev1.Pod, error) {
	want, err := pki.Fingerprints(bundle)
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(want)
	// List the workloads again after each wait, until no new namespace appears. A workload applied
	// during a wait is then restarted too.
	waited := map[string]bool{}
	var previous []workload
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		workloads, err := appliedWorkloads(ctx, r.apps)
		if err != nil {
			return nil, nil, err
		}
		// Do not lose a controller while waiting for namespace trust.
		current := make(map[workload]bool, len(workloads))
		for _, w := range workloads {
			current[w.identity()] = true
		}
		for _, w := range previous {
			if !current[w.identity()] {
				return nil, nil, fmt.Errorf("%s disappeared or changed ownership during rotation", w)
			}
		}
		previous = workloads
		pods, err := r.podsOf(ctx, workloads)
		if err != nil {
			return nil, nil, err
		}
		if err := r.abandoned(ctx, pods); err != nil {
			return nil, nil, err
		}
		// Mark the pods before the wait, in case a controller is deleted meanwhile, and again after
		// it. Pods that start later read the CAs that the control plane trusts now.
		if err := r.mark(ctx, workloads, pods, cas); err != nil {
			return nil, nil, err
		}
		more := false
		for _, w := range workloads {
			if waited[w.namespace] {
				continue
			}
			waited[w.namespace], more = true, true
			// A pod that starts during the wait may still read the old CAs, so the new pods are marked
			// before each repeated check. Only a pod that starts and loses its controller between two
			// markings is missed. The first check does not mark, because it runs for every namespace and
			// podsOf lists all of them: the requests would grow with the square of their number.
			repeated := false
			if err := poll.UntilDone(ctx, "kube-root-ca.crt of "+w.namespace+" to hold the Kubernetes CAs", r.interval, func(ctx context.Context) error {
				if repeated {
					started, err := r.podsOf(ctx, workloads)
					if err != nil {
						return err
					}
					if err := r.mark(ctx, workloads, started, cas); err != nil {
						return err
					}
				}
				repeated = true
				return rootCAHolds(ctx, r.core, w.namespace, want)
			}); err != nil {
				return nil, nil, err
			}
		}
		if !more {
			return workloads, pods, nil
		}
	}
}

// patchWorkload applies the strategic merge patch to the workload.
func patchWorkload(ctx context.Context, apps appsclient.AppsV1Interface, w workload, patch []byte) error {
	var err error
	switch w.kind {
	case "Deployment":
		_, err = apps.Deployments(w.namespace).Patch(ctx, w.name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	case "DaemonSet":
		_, err = apps.DaemonSets(w.namespace).Patch(ctx, w.name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	case "StatefulSet":
		_, err = apps.StatefulSets(w.namespace).Patch(ctx, w.name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	}
	return err
}

// unchanged reads the workload again. It returns an error if it is another object by now, if chalkd
// no longer applies it, or if rollsOut changed. mark leaves out the pods of a workload that does not
// roll out, so if it does by now, the restart could end while old pods without a mark still run. The
// next attempt marks them.
func (r addonRollout) unchanged(ctx context.Context, w workload) (workload, error) {
	var meta metav1.ObjectMeta
	var current workload
	var err error
	switch w.kind {
	case "Deployment":
		var d *appsv1.Deployment
		if d, err = r.apps.Deployments(w.namespace).Get(ctx, w.name, metav1.GetOptions{}); err == nil {
			meta, current = d.ObjectMeta, ofDeployment(d)
		}
	case "DaemonSet":
		var d *appsv1.DaemonSet
		if d, err = r.apps.DaemonSets(w.namespace).Get(ctx, w.name, metav1.GetOptions{}); err == nil {
			meta, current = d.ObjectMeta, ofDaemonSet(d)
		}
	case "StatefulSet":
		var s *appsv1.StatefulSet
		if s, err = r.apps.StatefulSets(w.namespace).Get(ctx, w.name, metav1.GetOptions{}); err == nil {
			meta, current = s.ObjectMeta, ofStatefulSet(s)
		}
	}
	if err != nil {
		return workload{}, err
	}
	if err := w.verify(meta); err != nil {
		return workload{}, err
	}
	switch {
	case !appliedByChalkd(meta):
		return workload{}, errors.New("chalkd no longer applies it")
	case current.rollsOut != w.rollsOut:
		return workload{}, errors.New("its update strategy, or whether it is paused, changed during the restart")
	}
	return current, nil
}

// appliedByChalkd reports whether chalkd applied the object.
func appliedByChalkd(meta metav1.ObjectMeta) bool {
	return slices.ContainsFunc(meta.ManagedFields, func(f metav1.ManagedFieldsEntry) bool {
		return f.Manager == kapply.FieldManager && f.Operation == metav1.ManagedFieldsOperationApply
	})
}

// appliedWorkloads lists the Deployments, DaemonSets and StatefulSets that chalkd applied, each
// kind sorted by namespace and name. They are chalkos's add-ons and the objects of every control
// plane's Addon documents, which may differ between control planes.
func appliedWorkloads(ctx context.Context, apps appsclient.AppsV1Interface) ([]workload, error) {
	var workloads []workload
	add := func(m metav1.ObjectMeta, w workload) {
		if appliedByChalkd(m) {
			workloads = append(workloads, w)
		}
	}
	sorted := func(start int) {
		slices.SortFunc(workloads[start:], func(a, b workload) int {
			return cmp.Or(strings.Compare(a.namespace, b.namespace), strings.Compare(a.name, b.name))
		})
	}
	deployments, err := apps.Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, d := range deployments.Items {
		add(d.ObjectMeta, ofDeployment(&d))
	}
	sorted(0)
	daemonSets, err := apps.DaemonSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	start := len(workloads)
	for _, d := range daemonSets.Items {
		add(d.ObjectMeta, ofDaemonSet(&d))
	}
	sorted(start)
	statefulSets, err := apps.StatefulSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	start = len(workloads)
	for _, s := range statefulSets.Items {
		add(s.ObjectMeta, ofStatefulSet(&s))
	}
	sorted(start)
	return workloads, nil
}

// rootCAsDigest returns a digest of the CAs in bundle in their order. The issuing CA comes first, so
// the accept and the switch of a rotation, which trust the same CAs, have different digests.
func rootCAsDigest(bundle string) (string, error) {
	fingerprints, err := pki.Fingerprints(bundle)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.Join(fingerprints, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

// notRestarted returns the workloads chalkd applied that were not restarted with the CAs in bundle,
// as namespace/kind/name.
func notRestarted(ctx context.Context, apps appsclient.AppsV1Interface, bundle string) ([]string, error) {
	want, err := rootCAsDigest(bundle)
	if err != nil {
		return nil, err
	}
	workloads, err := appliedWorkloads(ctx, apps)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, w := range workloads {
		if w.rootCAs != want {
			names = append(names, w.String())
		}
	}
	return names, nil
}

// rootCAHolds checks that a namespace's kube-root-ca.crt has exactly the CAs with the fingerprints
// in want. The controller-manager publishes the CAs it trusts there.
func rootCAHolds(ctx context.Context, client coreclient.ConfigMapsGetter, namespace string, want []string) error {
	cm, err := client.ConfigMaps(namespace).Get(ctx, rootCAConfigMap, metav1.GetOptions{})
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
func rolledOut(ctx context.Context, apps appsclient.AppsV1Interface, w workload) error {
	switch w.kind {
	case "Deployment":
		d, err := apps.Deployments(w.namespace).Get(ctx, w.name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if err := w.verify(d.ObjectMeta); err != nil {
			return poll.Permanent{Err: err}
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
		if err := w.verify(d.ObjectMeta); err != nil {
			return poll.Permanent{Err: err}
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
		if err := w.verify(s.ObjectMeta); err != nil {
			return poll.Permanent{Err: err}
		}
		st, want := s.Status, replicas(s.Spec.Replicas)
		if st.ObservedGeneration < s.Generation || st.UpdatedReplicas != want || st.ReadyReplicas != want || st.CurrentRevision != st.UpdateRevision {
			return fmt.Errorf("%d of %d pods updated and %d ready", st.UpdatedReplicas, want, st.ReadyReplicas)
		}
	}
	return nil
}

// replicas returns a workload's replica count. Unset means one.
func replicas(n *int32) int32 {
	if n == nil {
		return 1
	}
	return *n
}
