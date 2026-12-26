package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// upgradeCordon marks a Node that an upgrade cordoned. An upgrade makes only these nodes
// schedulable again, not those an operator cordoned.
const upgradeCordon = "chalkos.dev/upgrade-cordon"

// defaultDrainTimeout is how long a drain waits for pods by default.
const defaultDrainTimeout = 5 * time.Minute

// drainArgs are the arguments of a drain: the Node, how long to wait for its pods (zero means five
// minutes), and whether to evict pods with emptyDir volumes too.
type drainArgs struct {
	Node           string
	Timeout        time.Duration
	DeleteEmptyDir bool
}

// drain cordons a Node, marks the cordon as an upgrade's, and evicts the Node's pods. It uses the
// API server of this control plane, which must be an etcd member.
//
// A drain that fails to evict the pods leaves the Node cordoned. Its error does not say so, because
// what follows depends on the caller: a rolling reboot uncordons the Node after a failed drain,
// chalkctl node remove does not.
func (k *side) drain(ctx context.Context, a drainArgs) (drained, error) {
	if err := checkNodeName(a.Node); err != nil {
		return drained{}, err
	}
	cs, _, err := k.apiClient(k.etcdMember)
	if err != nil {
		return drained{}, err
	}
	name := a.Node
	marked, err := setCordon(ctx, cs, name, true)
	if err != nil {
		return drained{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(a.Timeout, defaultDrainTimeout))
	defer cancel()
	d, err := k.evictPods(ctx, cs, name, a.DeleteEmptyDir)
	if err != nil {
		if de, ok := errors.AsType[*drainError](err); ok {
			return drained{}, refuse(de.reason, "drain %s: %v", name, de.err)
		}
		return drained{}, fmt.Errorf("drain %s: %w", name, err)
	}
	d.marked = marked
	return d, nil
}

// uncordon makes a Node schedulable again if an upgrade cordoned it, and reports whether one had.
func (k *side) uncordon(ctx context.Context, node string) (bool, error) {
	if err := checkNodeName(node); err != nil {
		return false, err
	}
	cs, _, err := k.apiClient(k.etcdMember)
	if err != nil {
		return false, err
	}
	return setCordon(ctx, cs, node, false)
}

// setCordon cordons and marks a node, or uncordons a marked node and removes the mark. A node that
// was already cordoned without the mark is left unchanged. A marked node that was made schedulable
// in the meantime is cordoned again. The result is whether the node is marked after a cordon, or
// was marked before an uncordon.
func setCordon(ctx context.Context, cs kubernetes.Interface, name string, cordon bool) (bool, error) {
	var marked bool
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		_, marked = node.Annotations[upgradeCordon]
		switch {
		case cordon && node.Spec.Unschedulable:
			return nil
		case cordon:
			if node.Annotations == nil {
				node.Annotations = map[string]string{}
			}
			node.Annotations[upgradeCordon] = "true"
			node.Spec.Unschedulable = true
			marked = true
		case !marked:
			return nil
		default:
			delete(node.Annotations, upgradeCordon)
			node.Spec.Unschedulable = false
		}
		_, err = cs.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
		return err
	})
	switch {
	case apierrors.IsNotFound(err):
		return false, refuse(ReasonNoNode, "the cluster has no Node %s", name)
	case err != nil:
		return false, fmt.Errorf("cordon %s: %w", name, err)
	}
	return marked, nil
}

// drained is the result of a drain: what happened to the node's pods, as namespace/name, and
// whether the Node carries the upgrade's mark.
type drained struct {
	evicted, kept, unmanaged []string
	marked                   bool
}

// drainError is a final failure of a drain. Trying from another control plane would not help.
type drainError struct {
	reason string
	err    error
}

func (e *drainError) Error() string { return e.err.Error() }

// evictPods evicts the node's pods that have a controller, except those of DaemonSets. It retries
// while a PodDisruptionBudget or the API server refuses. It waits until the evicted pods and those
// already terminating are gone.
//
// Pods without a controller would never come back, so they stay and run again once the node is
// back. If pods have emptyDir volumes and deleteEmptyDir is not set, it evicts nothing, as an
// eviction would lose their data.
func (k *side) evictPods(ctx context.Context, cs kubernetes.Interface, node string, deleteEmptyDir bool) (drained, error) {
	pods, err := cs.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String()})
	if err != nil {
		return drained{}, err
	}
	var d drained
	var emptyDir []string
	pending := map[types.UID]corev1.Pod{}
	asked := map[types.UID]bool{}
	for _, p := range pods.Items {
		if p.Spec.NodeName != node {
			continue
		}
		if p.DeletionTimestamp != nil {
			pending[p.UID], asked[p.UID] = p, true
			continue
		}
		name := p.Namespace + "/" + p.Name
		owner := metav1.GetControllerOf(&p)
		_, mirror := p.Annotations[corev1.MirrorPodAnnotationKey]
		switch {
		case p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed, mirror, owner != nil && owner.Kind == "DaemonSet":
			d.kept = append(d.kept, name)
		case owner == nil:
			d.unmanaged = append(d.unmanaged, name)
		default:
			if slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool { return v.EmptyDir != nil }) {
				emptyDir = append(emptyDir, name)
			}
			d.evicted = append(d.evicted, name)
			pending[p.UID] = p
		}
	}
	for _, names := range [][]string{d.evicted, d.kept, d.unmanaged, emptyDir} {
		slices.Sort(names)
	}
	if len(emptyDir) > 0 && !deleteEmptyDir {
		return drained{}, &drainError{ReasonEmptyDirVolumes, emptyDirError(emptyDir)}
	}
	// failing maps each pod that is not evicted yet to the error of its last eviction.
	failing := map[types.UID]string{}
	for len(pending) > 0 {
		var refused []string
		for uid, p := range pending {
			if asked[uid] {
				continue
			}
			err := cs.PolicyV1().Evictions(p.Namespace).Evict(ctx, &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace}})
			code, refusal := evictionRefusal(err)
			switch {
			case err == nil:
				asked[uid] = true
				delete(failing, uid)
			case apierrors.IsNotFound(err):
				delete(pending, uid)
			case ctx.Err() != nil:
				// The drain's timeout passed during the request. The select below handles it.
			case refusal:
				// A final refusal: a retry, here or on another control plane, gets the same answer.
				refused = append(refused, fmt.Sprintf("%s/%s: %v", p.Namespace, p.Name, err))
			case code != 0 || isTimeout(err):
				// Worth a retry. Either a PodDisruptionBudget allows no disruption until another
				// pod is ready, or the API server failed or did not answer in time.
				failing[uid] = fmt.Sprintf("%s/%s: %v", p.Namespace, p.Name, err)
			default:
				return drained{}, fmt.Errorf("evict %s/%s: %w", p.Namespace, p.Name, err)
			}
		}
		if len(refused) > 0 {
			slices.Sort(refused)
			return drained{}, &drainError{ReasonDrainFailed, fmt.Errorf("evictions refused: %s", strings.Join(refused, "; "))}
		}
		for uid, p := range pending {
			current, err := cs.CoreV1().Pods(p.Namespace).Get(ctx, p.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) || err == nil && current.UID != uid {
				delete(pending, uid)
			}
		}
		if len(pending) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			var left, why []string
			for uid, p := range pending {
				left = append(left, p.Namespace+"/"+p.Name)
				if f, ok := failing[uid]; ok {
					why = append(why, f)
				}
			}
			slices.Sort(left)
			slices.Sort(why)
			msg := "they did not stop"
			switch {
			case len(why) == len(left):
				msg = strings.Join(why, "; ")
			case len(why) > 0:
				msg = strings.Join(why, "; ") + "; the others did not stop"
			}
			// This is final: the same pods would hold up another drain too, even from another
			// control plane.
			return drained{}, &drainError{ReasonDrainFailed, fmt.Errorf("pods %s still run: %s", strings.Join(left, ", "), msg)}
		case <-time.After(k.timing.Poll):
		}
	}
	return d, nil
}

// emptyDirError refuses to drain a node because an eviction would delete the data of pods' emptyDir
// volumes. It lists the pods as namespace/name.
type emptyDirError []string

func (e emptyDirError) Error() string {
	return fmt.Sprintf("pods %s have emptyDir volumes, whose data an eviction deletes; pass --set k8s.deleteEmptyDir=true to evict them", strings.Join(e, ", "))
}

// evictionRefusal returns the HTTP status the API server answered an eviction with, and whether the
// refusal is final. Client errors are final, except "too many requests": a PodDisruptionBudget
// answers that while it allows no disruption.
func evictionRefusal(err error) (int32, bool) {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return 0, false
	}
	code := status.Status().Code
	return code, code >= 400 && code < 500 && code != http.StatusTooManyRequests
}

// isTimeout reports whether a request was not answered in time.
func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// checkNodeName refuses invalid Kubernetes node names, such as W1 for w1.
func checkNodeName(name string) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return refuse(ReasonNoNode, "the node name %q is invalid: %s", name, strings.Join(errs, "; "))
	}
	return nil
}
