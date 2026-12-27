package agent

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/kubernetes"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/manifests"
)

// ControlPlanePod is a static pod of the control plane as seen through its mirror pod. Message says
// what is wrong with it and is empty when nothing is.
type ControlPlanePod struct {
	Name    string `json:"name"`
	Image   string `json:"image"`
	Ready   bool   `json:"ready"`
	Message string `json:"message,omitempty"`
}

// controlPlanePods reads the mirror pods of the node's API server, controller manager, scheduler
// and etcd. It returns them in that order, each with what is wrong with it, and a summary.
//
// The summary is controlPlaneCurrent once each runs the cluster's image and is Ready, and the first
// problem otherwise. The kubelet replaces the mirror pod together with its static pod, so a Ready
// mirror pod with the new image belongs to the new pod. etcd counts too, because the API server
// answers while the previous etcd pod still runs. If the pods cannot be listed, the list is empty
// and the summary says why.
func controlPlanePods(ctx context.Context, cs kubernetes.Interface, c k8s.Cluster, node string) ([]*ControlPlanePod, string) {
	pods, err := cs.CoreV1().Pods(metav1.NamespaceSystem).List(ctx, metav1.ListOptions{
		LabelSelector: manifests.Selector(""),
		FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String(),
		// "0" serves the list from the API server's watch cache. A list of the latest version would
		// read etcd.
		ResourceVersion: "0",
	})
	if err != nil {
		return nil, fmt.Sprintf("its static pods are unknown: %v", err)
	}
	byComponent := map[string]*corev1.Pod{}
	for i := range pods.Items {
		p := &pods.Items[i]
		// Check the field selector again, because a client that ignores it, such as client-go's
		// fake, returns every node's pods.
		if _, mirror := p.Annotations[corev1.MirrorPodAnnotationKey]; mirror && p.Spec.NodeName == node {
			byComponent[p.Labels[manifests.LabelComponent]] = p
		}
	}
	var list []*ControlPlanePod
	summary := controlPlaneCurrent
	for _, want := range []struct {
		component, image string
	}{
		{"kube-apiserver", c.Images.KubeAPIServer},
		{"kube-controller-manager", c.Images.KubeControllerManager},
		{"kube-scheduler", c.Images.KubeScheduler},
		{"etcd", c.Images.Etcd},
	} {
		cp := &ControlPlanePod{Name: want.component}
		p := byComponent[want.component]
		if p != nil {
			cp.Ready = podReady(p)
			if len(p.Spec.Containers) > 0 {
				cp.Image = p.Spec.Containers[0].Image
			}
		}
		switch {
		case p == nil:
			cp.Message = want.component + " has no mirror pod yet"
		case len(p.Spec.Containers) == 0:
			cp.Message = want.component + " has no container"
		case cp.Image != want.image:
			cp.Message = fmt.Sprintf("%s runs %s, not %s", want.component, cp.Image, want.image)
		case !cp.Ready:
			cp.Message = want.component + " is not Ready"
		}
		if cp.Message != "" && summary == controlPlaneCurrent {
			summary = cp.Message
		}
		list = append(list, cp)
	}
	return list, summary
}

// staticPodsOnFiles checks that each static pod written on the node runs with its current flags and
// the node's current files in PKI. want has the written pods by component. The mirror pod must have
// the same command and the same hash of the files it mounts, and be Ready, which shows that the
// kubelet replaced the pod after either changed.
//
// The kubelet also restarts a pod for a new encryption config or trust bundle. Checking the served
// certificates alone would miss that.
func staticPodsOnFiles(ctx context.Context, cs kubernetes.Interface, node string, want map[string]*corev1.Pod) error {
	pods, err := cs.CoreV1().Pods(metav1.NamespaceSystem).List(ctx, metav1.ListOptions{
		LabelSelector: manifests.Selector(""),
		FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String(),
		// The watch cache may return an older state of the pods. This only makes the check wait
		// longer.
		ResourceVersion: "0",
	})
	if err != nil {
		return fmt.Errorf("its static pods are unknown: %w", err)
	}
	byComponent := map[string]*corev1.Pod{}
	for i := range pods.Items {
		p := &pods.Items[i]
		if _, mirror := p.Annotations[corev1.MirrorPodAnnotationKey]; mirror && p.Spec.NodeName == node {
			byComponent[p.Labels[manifests.LabelComponent]] = p
		}
	}
	for _, component := range slices.Sorted(maps.Keys(want)) {
		switch p := byComponent[component]; {
		case p == nil:
			return fmt.Errorf("%s has no mirror pod yet", component)
		case p.Annotations[manifests.CertificatesAnnotation] != want[component].Annotations[manifests.CertificatesAnnotation]:
			return fmt.Errorf("%s runs on files the node replaced", component)
		case !slices.Equal(p.Spec.Containers[0].Command, want[component].Spec.Containers[0].Command):
			return fmt.Errorf("%s runs with flags the node replaced", component)
		case !podReady(p):
			return fmt.Errorf("%s is not Ready", component)
		}
	}
	return nil
}

// podReady reports whether the pod's Ready condition is True.
func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// readyDaemonSets returns the DaemonSets, as namespace/name, that have a Ready pod among pods. A
// pod that is being deleted does not count, because a new one replaces it. Neither does a pod whose
// status is from before the node's boot.
func (k *side) readyDaemonSets(pods []corev1.Pod) []string {
	var names []string
	for _, p := range pods {
		owner := metav1.GetControllerOf(&p)
		if owner != nil && owner.Kind == "DaemonSet" && p.DeletionTimestamp == nil && podReady(&p) && k.runsInThisBoot(&p) {
			names = append(names, p.Namespace+"/"+owner.Name)
		}
	}
	return names
}

// tasksDir is where containerd keeps a directory for each container it runs, named by the
// container's ID. It is empty after a boot, like all of /run. The layout is internal to containerd;
// the end-to-end test of a reboot covers it.
const tasksDir = "/run/containerd/io.containerd.runtime.v2.task/k8s.io"

// runsInThisBoot reports whether containerd runs the containers that the pod's status names. The
// kubelet starts new containers after a boot, so a status from before it names none that runs. Init
// containers have ended and do not count.
func (k *side) runsInThisBoot(p *corev1.Pod) bool {
	for _, c := range p.Status.ContainerStatuses {
		id, found := strings.CutPrefix(c.ContainerID, "containerd://")
		if !found || id == "" {
			return false
		}
		if _, err := os.Stat(filepath.Join(k.o.TasksDir, id)); err != nil {
			return false
		}
	}
	return len(p.Status.ContainerStatuses) > 0
}

// maxPodsNotRunning is how many pods that do not run the status lists at most.
const maxPodsNotRunning = 20

// NodePod is a pod bound to the node that does not run, with the reason.
type NodePod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Reason    string `json:"reason,omitempty"`
}

// podsNotRunning returns the first maxPodsNotRunning pods that do not run (see notRunning), and how
// many there are in total. They are sorted by phaseOrder, namespace and name.
func podsNotRunning(pods []corev1.Pod) ([]*NodePod, int) {
	var list []*NodePod
	for _, p := range pods {
		if reason, ok := notRunning(p); ok {
			list = append(list, &NodePod{Namespace: p.Namespace, Name: p.Name, Phase: string(p.Status.Phase), Reason: reason})
		}
	}
	slices.SortFunc(list, func(a, b *NodePod) int {
		return cmp.Or(cmp.Compare(phaseOrder(a.Phase), phaseOrder(b.Phase)), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return list[:min(len(list), maxPodsNotRunning)], len(list)
}

// phaseOrder sorts pods that do not run: pending pods first, then running ones with a problem, then
// failed ones, then the rest.
func phaseOrder(phase string) int {
	switch corev1.PodPhase(phase) {
	case corev1.PodPending:
		return 0
	case corev1.PodRunning:
		return 1
	case corev1.PodFailed:
		return 2
	}
	return 3
}

// notRunning reports whether a pod does not run, and why. This is the case when its phase is
// neither Running nor Succeeded, or when it is Running and a container is waiting. A failed pod of
// a Job is not reported, because it is only the record of a finished run. The reason comes from
// containerProblem, or else from the pod itself.
func notRunning(p corev1.Pod) (reason string, ok bool) {
	reason, waits := containerProblem(p.Status)
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		return "", false
	case corev1.PodRunning:
		return reason, waits
	case corev1.PodFailed:
		if ownedByJob(p) {
			return "", false
		}
	}
	return cmp.Or(reason, p.Status.Reason), true
}

// containerProblem returns why a container of the pod does not run. The first init container that
// is waiting with a reason or ended with an error comes first, with the prefix Init: as in kubectl.
// Otherwise it is the first waiting container. waits is set when the container found is waiting.
func containerProblem(s corev1.PodStatus) (reason string, waits bool) {
	for _, c := range s.InitContainerStatuses {
		switch {
		case c.State.Waiting != nil && c.State.Waiting.Reason != "":
			return "Init:" + c.State.Waiting.Reason, true
		case c.State.Terminated != nil && c.State.Terminated.ExitCode != 0:
			return "Init:" + cmp.Or(c.State.Terminated.Reason, "Error"), false
		}
	}
	for _, c := range s.ContainerStatuses {
		if c.State.Waiting != nil {
			return c.State.Waiting.Reason, true
		}
	}
	return "", false
}

// ownedByJob reports whether a Job owns the pod.
func ownedByJob(p corev1.Pod) bool {
	return slices.ContainsFunc(p.OwnerReferences, func(o metav1.OwnerReference) bool { return o.Kind == "Job" })
}
