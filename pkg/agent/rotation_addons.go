package agent

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
)

// restartedAnnotation is the annotation of a workload's pod template that restarting it for a
// rotation sets, as kubectl rollout restart sets its own.
const restartedAnnotation = "chalkos.dev/restarted-at"

// workload is a Deployment, DaemonSet or StatefulSet that chalkd applied.
type workload struct {
	kind, namespace, name string
	uid                   types.UID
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
	apps       appsclient.AppsV1Interface
	configMaps coreclient.ConfigMapsGetter
	interval   time.Duration
	now        func() time.Time
}

// restart restarts the workloads chalkd applied once kube-root-ca.crt holds all of bundle's
// CAs in their namespaces, as a pod reads its service account's CAs at start, and waits for their
// rollouts. A workload that only updates its pods when they are deleted is restarted and returned
// in notWaited instead.
func (r addonRollout) restart(ctx context.Context, bundle string) (restarted, notWaited []string, err error) {
	workloads, err := r.discover(ctx, bundle)
	if err != nil {
		return nil, nil, err
	}
	stamp := r.now().UTC().Format(time.RFC3339)
	var rollouts []workload
	for _, w := range workloads {
		// A workload replaced since the list by one chalkd did not apply is not an add-on.
		if ok, err := stillApplied(ctx, r.apps, w); err != nil {
			return restarted, notWaited, fmt.Errorf("read %s: %w", w, err)
		} else if !ok {
			return restarted, notWaited, fmt.Errorf("%s is no longer applied by chalkd", w)
		}
		if err := ctx.Err(); err != nil {
			return restarted, notWaited, err
		}
		// Bind the patch to the object we checked even if the name is reused.
		patch := fmt.Appendf(nil, `{"metadata":{"uid":%q},"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`, w.uid, restartedAnnotation, stamp)
		rollsOut, err := patchWorkload(ctx, r.apps, w, patch)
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
	return restarted, notWaited, nil
}

// discover waits for trust in every add-on namespace before making any changes.
func (r addonRollout) discover(ctx context.Context, bundle string) ([]workload, error) {
	want, err := pki.Fingerprints(bundle)
	if err != nil {
		return nil, err
	}
	slices.Sort(want)
	// The workloads are listed again after each wait, until a list names no namespace not waited
	// for, so one applied during a wait is restarted too.
	waited := map[string]bool{}
	var previous []workload
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		workloads, err := appliedWorkloads(ctx, r.apps)
		if err != nil {
			return nil, err
		}
		// Do not lose a controller while waiting for namespace trust.
		current := make(map[workload]bool, len(workloads))
		for _, w := range workloads {
			current[w] = true
		}
		for _, w := range previous {
			if !current[w] {
				return nil, fmt.Errorf("%s disappeared or changed ownership during rotation", w)
			}
		}
		previous = workloads
		more := false
		for _, w := range workloads {
			if waited[w.namespace] {
				continue
			}
			waited[w.namespace], more = true, true
			if err := poll.UntilDone(ctx, "kube-root-ca.crt of "+w.namespace+" to hold the Kubernetes CAs", r.interval, func(ctx context.Context) error {
				return rootCAHolds(ctx, r.configMaps, w.namespace, want)
			}); err != nil {
				return nil, err
			}
		}
		if !more {
			return workloads, nil
		}
	}
}

// patchWorkload reports whether the controller will replace all pods automatically.
func patchWorkload(ctx context.Context, apps appsclient.AppsV1Interface, w workload, patch []byte) (bool, error) {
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
	return rollsOut, err
}

// stillApplied reports whether the workload exists and chalkd applied it.
func stillApplied(ctx context.Context, apps appsclient.AppsV1Interface, w workload) (bool, error) {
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
	if err != nil {
		return false, err
	}
	return appliedByChalkd(meta), w.verify(meta)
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
func appliedWorkloads(ctx context.Context, apps appsclient.AppsV1Interface) ([]workload, error) {
	var workloads []workload
	// add adds a kind's workloads that chalkd applied, in namespace and name order.
	add := func(kind string, metas []metav1.ObjectMeta) {
		start := len(workloads)
		for _, m := range metas {
			if appliedByChalkd(m) {
				workloads = append(workloads, workload{kind, m.Namespace, m.Name, m.UID})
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

// replicas is a workload's replica count, which is one when the specification sets none.
func replicas(n *int32) int32 {
	if n == nil {
		return 1
	}
	return *n
}
