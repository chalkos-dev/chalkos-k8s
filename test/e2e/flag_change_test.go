package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// changeFlag gives cp1 a flag of the scheduler with chalkctl config apply and takes it away again
// with chalkctl config rollback, which does not wait a minute for the cluster to settle. Each time
// the kubelet replaces the scheduler's pod, and etcd, the API server and the controller manager run
// on in their pods, because the node keeps their certificates.
//
// The flag is in the Cluster document of the fixtures' copy, which has its old content afterwards.
func (c *kubernetesCluster) changeFlag(t *testing.T) {
	path := filepath.Join(fixtures, "cluster", "k8s.yaml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const field = "\n  ipFamilies:"
	changed := strings.Replace(string(original), field, "\n  extraArgs: {kube-scheduler: {v: \"3\"}}"+field, 1)
	if changed == string(original) {
		t.Fatalf("%s has no line for the flag to go before", path)
	}
	before := c.staticPods(t)
	// The second step writes the old content too, but does not run when the first one fails.
	defer func() {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Error(err)
		}
	}()
	for _, step := range []struct {
		name, document, command string
		flag                    bool
	}{{"the new flag", changed, "apply", true}, {"the old flags", string(original), "rollback", false}} {
		if err := os.WriteFile(path, []byte(step.document), 0o600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if out, err := labtest.ChalkctlAt(t, nil, c.file, "config", step.command, "cp1"); err != nil {
			t.Fatalf("config %s cp1 for %s: %v\n%s", step.command, step.name, err, out)
		}
		labtest.WaitFor(t, 5*time.Minute, "cp1's control plane running with "+step.name, func() error {
			pod, err := c.cs.CoreV1().Pods(metav1.NamespaceSystem).Get(t.Context(), "kube-scheduler-cp1", metav1.GetOptions{})
			if err != nil {
				return err
			}
			if slices.Contains(pod.Spec.Containers[0].Command, "--v=3") != step.flag {
				return fmt.Errorf("the scheduler runs with %v", pod.Spec.Containers[0].Command)
			}
			// The status below reads the pods from a cache, which can still hold the previous scheduler.
			if !slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
				return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
			}) {
				return fmt.Errorf("the scheduler with %s is not Ready", step.name)
			}
			// The new scheduler shows that the node is prepared again. From then on the control
			// plane is only current once every static pod runs on the node's certificates. If the
			// node had issued new ones, all four pods would have been replaced by then.
			out, err := labtest.ChalkctlAt(t, nil, c.file, "status", "cp1")
			if err != nil || !strings.Contains(out, "control plane: current") {
				return fmt.Errorf("the status of cp1: %v\n%s", err, out)
			}
			return nil
		})
		t.Logf("cp1 ran with %s after %v", step.name, time.Since(start).Round(time.Second))
		after := c.staticPods(t)
		for component, pod := range after {
			if replaced := pod != before[component]; replaced != (component == "kube-scheduler") {
				t.Errorf("with %s of the scheduler, %s has the pod %s, and had %s before", step.name, component, pod, before[component])
			}
		}
		before = after
	}
}

// staticPods returns the UIDs of the pods of cp1's control plane by component. The kubelet gives a
// static pod a new mirror pod, and so a new UID, only when its manifest changed. A container that
// ended by itself starts again in the same pod.
func (c *kubernetesCluster) staticPods(t *testing.T) map[string]types.UID {
	t.Helper()
	uids := map[string]types.UID{}
	for _, component := range []string{"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"} {
		pod, err := c.cs.CoreV1().Pods(metav1.NamespaceSystem).Get(t.Context(), component+"-cp1", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		uids[component] = pod.UID
	}
	return uids
}
