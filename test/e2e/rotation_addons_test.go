package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"

	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
)

// The add-on of rotatePastBrokenAddon:
//   - brokenAddon is the name of its Deployment and the value of its pods' label app.
//   - brokenAddonReady is a condition its pods need to be Ready. Only the test sets it, and only on
//     the first pod. So the new pod of a restart runs but never becomes Ready, and the Deployment
//     keeps the old one.
const (
	brokenAddon      = "broken-addon"
	brokenAddonReady = "chalkos.dev/e2e-ready"
)

// rotatePastBrokenAddon rotates target, the Kubernetes CAs, up to the guards of the finish while an
// add-on cannot roll out. It returns the output of the last chalkctl rotate.
//
//   - The accept restarts the add-ons and waits for the new pod. The test ends chalkctl there
//     instead of waiting for the ten minutes that the restart may take.
//   - --resume must not pass the accept, although the add-on's template already names the current
//     CAs. The gate names the add-on's old pod.
//   - The repeated restart waits for the same rollout again. During this wait, the test deletes the
//     Deployment and keeps its pods. No add-on replaces the old pod any more, so the restart must
//     name it and wait until it is deleted.
//   - After that, the same command goes on.
func (c *kubernetesCluster) rotatePastBrokenAddon(t *testing.T, target string) string {
	t.Helper()
	ctx := t.Context()
	pods := c.cs.CoreV1().Pods("default")
	ofAddon := metav1.ListOptions{LabelSelector: "app=" + brokenAddon}
	oldPod := c.startBrokenAddon(t)

	begun := startChalkctl(t, c.file, "rotate", target)
	labtest.WaitFor(t, 5*time.Minute, "the new pod of "+brokenAddon+" running beside "+oldPod, func() error {
		if begun.hasEnded() {
			t.Fatalf("rotate %s ended while %s cannot roll out: %v\n%s", target, brokenAddon, begun.err, begun.output())
		}
		list, err := pods.List(ctx, ofAddon)
		if err != nil {
			return err
		}
		running := 0
		for _, pod := range list.Items {
			if pod.Status.Phase == corev1.PodRunning {
				running++
			}
		}
		if running != 2 {
			return fmt.Errorf("%d of its %d pods run", running, len(list.Items))
		}
		return nil
	})
	// The gate asks for the control plane's static pods first. Once they run on the files of the
	// accept, only the add-ons can hold it.
	labtest.WaitFor(t, 5*time.Minute, "cp1's control plane running on the files of the accept", func() error {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "hook", "cp1", "components-current", "--arg", "files=true")
		if err != nil {
			return err
		}
		if !strings.Contains(out, "components-current  OK") {
			return errors.New(out)
		}
		return nil
	})
	begun.end()
	// If an attempt failed, this command has repeated its restart too. That must not count below.
	repeatedBefore, err := c.repeatedRestarts(t)
	if err != nil {
		t.Fatal(err)
	}

	resumed := startChalkctl(t, c.file, "rotate", target, "--resume")
	gate := regexp.MustCompile(`gate components-current on cp1: RETRY ".*default/Pod/` + oldPod)
	if err := resumed.waitFor(gate, "gate components-current on cp1: OK"); err != nil {
		t.Errorf("rotate %s --resume while %s cannot roll out: %v\n%s", target, brokenAddon, err, resumed.output())
	}
	// The docs tell operators to find the pods by this label. The namespace also has the pod server,
	// which belongs to no add-on, and the add-on's new pod.
	marked, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "chalkos.dev/replace"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, pod := range marked.Items {
		names = append(names, pod.Name)
	}
	if !slices.Equal(names, []string{oldPod}) {
		t.Errorf("the restart marked the pods %v of the namespace default, want %s alone", names, oldPod)
	}

	// Delete the Deployment during a restart, not between two. chalkctl prints nothing before the
	// restart answers, but the agent logs that it leaves the rollout to the Deployment.
	labtest.WaitFor(t, 3*time.Minute, "the repeated restart waiting for "+brokenAddon, func() error {
		repeated, err := c.repeatedRestarts(t)
		if err != nil {
			return err
		}
		if repeated == repeatedBefore {
			return fmt.Errorf("the agent logged %d repeated restarts, as many as before --resume", repeated)
		}
		return nil
	})
	keepPods := metav1.DeletePropagationOrphan
	if err := c.cs.AppsV1().Deployments("default").Delete(ctx, brokenAddon, metav1.DeleteOptions{PropagationPolicy: &keepPods}); err != nil {
		t.Fatal(err)
	}
	abandoned := regexp.MustCompile(`restart-addons on cp1: RETRY "delete these pods, .*: default/` + oldPod + `"`)
	if err := resumed.waitFor(abandoned, "restart-addons on cp1: OK"); err != nil {
		t.Errorf("rotate %s --resume while %s runs without its Deployment: %v\n%s", target, oldPod, err, resumed.output())
	}

	if err := pods.Delete(ctx, oldPod, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	// The ReplicaSets outlived the Deployment too. Their pods started before the accept was over, so
	// they would hold the finish.
	withPods := metav1.DeletePropagationBackground
	if err := c.cs.AppsV1().ReplicaSets("default").DeleteCollection(ctx, metav1.DeleteOptions{PropagationPolicy: &withPods}, ofAddon); err != nil {
		t.Fatal(err)
	}
	<-resumed.ended
	if resumed.err != nil {
		t.Fatalf("rotate %s --resume after %s was deleted: %v\n%s", target, oldPod, resumed.err, resumed.output())
	}
	return resumed.output()
}

// repeatedRestarts returns how often the agent on cp1 has logged since the boot that a restart
// leaves the rollout of brokenAddon to its Deployment, because an earlier restart began it.
func (c *kubernetesCluster) repeatedRestarts(t *testing.T) (int, error) {
	t.Helper()
	out, err := labtest.ChalkctlAt(t, nil, c.file, "logs", "cp1", "--unit", "k8s-agent.service")
	return strings.Count(out, "default/Deployment/"+brokenAddon+" still restarts"), err
}

// startBrokenAddon applies the Deployment brokenAddon, waits until its pod is Ready and returns the
// pod's name.
//
// It applies the Deployment with the code and the field manager with which the agent applies the
// objects of Addon documents, and by which the agent finds the add-ons. An Addon document would
// bring the Deployment back when the agent restarts for the materials of the next phase.
func (c *kubernetesCluster) startBrokenAddon(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	labels := map[string]string{"app": brokenAddon}
	// With one replica, the default strategy keeps the old pod until the new one is Ready.
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: brokenAddon, Namespace: "default"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ReadinessGates: []corev1.PodReadinessGate{{ConditionType: brokenAddonReady}},
					Containers:     []corev1.Container{{Name: "busybox", Image: busybox, Command: []string{"tail", "-f", "/dev/null"}}},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	applier, err := kapply.NewApplier(c.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := applier.Apply(ctx, []map[string]any{object}); err != nil {
		t.Fatal(err)
	}
	pods := c.cs.CoreV1().Pods("default")
	var name string
	labtest.WaitFor(t, 2*time.Minute, "the pod of "+brokenAddon, func() error {
		list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "app=" + brokenAddon})
		if err != nil {
			return err
		}
		if len(list.Items) != 1 {
			return fmt.Errorf("it has %d pods, want one", len(list.Items))
		}
		name = list.Items[0].Name
		return nil
	})
	ready := fmt.Appendf(nil, `{"status":{"conditions":[{"type":%q,"status":"True"}]}}`, brokenAddonReady)
	if _, err := pods.Patch(ctx, name, types.StrategicMergePatchType, ready, metav1.PatchOptions{}, "status"); err != nil {
		t.Fatal(err)
	}
	labtest.WaitFor(t, 3*time.Minute, "the pod of "+brokenAddon+" being Ready", func() error {
		deployment, err := c.cs.AppsV1().Deployments("default").Get(ctx, brokenAddon, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if deployment.Status.AvailableReplicas != 1 {
			return fmt.Errorf("its status is %+v", deployment.Status)
		}
		return nil
	})
	return name
}

// runningChalkctl is a chalkctl command that runs while the test changes the cluster and reads what
// it printed so far. labtest's functions return the output only at the end.
type runningChalkctl struct {
	// ended is closed once the command has ended. err is its error and is only set by then.
	ended chan struct{}
	err   error
	stop  context.CancelFunc

	mu      sync.Mutex
	printed strings.Builder
	// wrote has a value if the command printed anything since waitFor last looked.
	wrote chan struct{}
}

// startChalkctl starts chalkctl with args, the cluster files at file and the secrets file
// CHALKLAB_SECRETS. It ends with the test at the latest, which then logs the output.
func startChalkctl(t *testing.T, file string, args ...string) *runningChalkctl {
	t.Helper()
	// One command waits for the add-on and then runs three phases.
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Minute)
	r := &runningChalkctl{ended: make(chan struct{}), stop: stop, wrote: make(chan struct{}, 1)}
	cmd := exec.CommandContext(ctx, os.Getenv("CHALKLAB_CHALKCTL"), append(args, "--file", file, "--secrets", os.Getenv("CHALKLAB_SECRETS"))...)
	cmd.Stdout, cmd.Stderr = r, r
	// SIGTERM lets chalkctl end its call to the node and release the run lock.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Minute
	if err := cmd.Start(); err != nil {
		stop()
		t.Fatal(err)
	}
	go func() {
		r.err = cmd.Wait()
		close(r.ended)
	}()
	t.Cleanup(func() {
		r.end()
		t.Logf("chalkctl %s: %v\n%s", strings.Join(args, " "), r.err, r.output())
	})
	return r
}

// Write adds to the output. The command's stdout and stderr go there.
func (r *runningChalkctl) Write(data []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case r.wrote <- struct{}{}:
	default:
	}
	return r.printed.Write(data)
}

// output returns what the command printed so far.
func (r *runningChalkctl) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.printed.String()
}

func (r *runningChalkctl) hasEnded() bool {
	select {
	case <-r.ended:
		return true
	default:
		return false
	}
}

// end stops the command if it still runs, and waits until it has ended.
func (r *runningChalkctl) end() {
	r.stop()
	<-r.ended
}

// waitFor waits until the output matches want. It returns an error if the command prints tooFar,
// which means that the rotation went on, or if it ends.
func (r *runningChalkctl) waitFor(want *regexp.Regexp, tooFar string) error {
	const limit = 5 * time.Minute
	timeout := time.After(limit)
	for {
		// Look for the end first, so that the output read after it is complete.
		ended := r.hasEnded()
		output := r.output()
		// Several lines can arrive at once, so want alone does not show that the rotation stopped.
		switch {
		case strings.Contains(output, tooFar):
			return fmt.Errorf("it went on with %q, want %q", tooFar, want)
		case want.MatchString(output):
			return nil
		case ended:
			return fmt.Errorf("it ended without %q: %v", want, r.err)
		}
		select {
		case <-r.wrote:
		case <-r.ended:
		case <-timeout:
			return fmt.Errorf("it did not print %q within %v", want, limit)
		}
	}
}
