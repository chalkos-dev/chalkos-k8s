package e2e

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"

	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// removeUnregistered takes two nodes out of the cluster that never registered with it. They exist
// only in the cluster files of unregistered.yaml, so the API server has no Node of theirs:
//   - w2, a worker, goes with chalkctl node remove. cp1 finds no Node to drain, and the removal
//     goes on without a drain.
//   - cp2, a control plane that never joined etcd, goes with chalkctl node revoke --retire, because
//     node remove would have to ask cp2 to leave etcd. The command needs no answer from cp2. It
//     tries to push the new trust lists to every node and goes on without those that do not answer.
//
// Before, the API server would register a Node of either name. Afterwards it refuses both.
func (c *kubernetesCluster) removeUnregistered(t *testing.T) {
	for _, step := range []struct {
		node string
		args []string
		// want are lines that the command prints, and unwanted are the starts of lines that it does
		// not print.
		want, unwanted []string
	}{
		{
			node: "w2", args: []string{"node", "remove", "w2"},
			want: []string{
				"drain on cp1: DENIED k8s/NO_NODE (done)",
				"retired: w2 (cluster lab)",
				"revoke on cp1: OK \"w2 added to the admission-policy list\"",
			},
		},
		{
			node: "cp2", args: []string{"node", "revoke", "cp2", "--retire"},
			want: []string{
				"retired: cp2 (cluster lab)",
				"revoke on cp1: OK \"cp2 added to the admission-policy list\"",
			},
			unwanted: []string{"drain on ", "etcd-leave on "},
		},
	} {
		if err := c.tryRegistration(t, step.node); err != nil {
			t.Fatalf("a Node %s before its name is retired: %v", step.node, err)
		}
		args := append(step.args, "--address", "cp1="+c.Nodes["cp1"].Addr)
		out, err := labtest.ChalkctlAt(t, nil, filepath.Join(fixtures, "unregistered.yaml"), args...)
		if err != nil {
			t.Fatalf("%s: %v\n%s", strings.Join(step.args, " "), err, out)
		}
		for _, line := range step.want {
			if !strings.Contains(out, line) {
				t.Errorf("%s did not print %q:\n%s", strings.Join(step.args, " "), line, out)
			}
		}
		for _, line := range step.unwanted {
			if strings.Contains(out, line) {
				t.Errorf("%s ran a hook that it leaves out, %q:\n%s", strings.Join(step.args, " "), line, out)
			}
		}
		// The API server reads a changed policy a moment later.
		labtest.WaitFor(t, time.Minute, "the API server refusing the retired "+step.node, func() error {
			err := c.tryRegistration(t, step.node)
			if err == nil {
				return errors.New("it still registers a Node " + step.node)
			}
			if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "node "+step.node+" is retired") {
				return fmt.Errorf("it refuses the Node for another reason: %w", err)
			}
			return nil
		})
	}
}

// tryRegistration creates the Node name with the identity of its kubelet, as a dry run, and returns
// the API server's error.
func (c *kubernetesCluster) tryRegistration(t *testing.T, name string) error {
	t.Helper()
	cfg := rest.CopyConfig(c.cfg)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: kpki.NodeUserPrefix + name, Groups: []string{kpki.NodesGroup}}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
	_, err = cs.CoreV1().Nodes().Create(t.Context(), node, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	return err
}
