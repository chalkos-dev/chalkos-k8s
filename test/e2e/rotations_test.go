package e2e

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// stoppedRotation delivers a changed Addon document and changed materials to cp1 in one config
// apply. While a control plane keeps its image, only a rotation changes its materials, and it
// delivers them without documents. But a rotation can stop before a node has them. The next config
// apply then brings the node both.
//
// The rotation of the service-account key stops here because its calls to cp1 may take only 1ns.
// By then chalkctl has recorded the accept phase in the secrets file. The phase rotations resumes
// it.
//
// chalkd first reloads the agent for the document, which loads the new materials too, and then
// restarts it for the materials. Whether the object is applied before or after the restart is open,
// so the test does not check it. The restart alone would bring the object too, so the phase addon
// and not this one tests the reload.
func (c *kubernetesCluster) stoppedRotation(t *testing.T) {
	target := clusterName + "/serviceAccountKey"
	out, err := labtest.ChalkctlAt(t, nil, c.file, "rotate", target, "--timeout", "1ns")
	if err == nil || !strings.Contains(out, "the accept phase of rotation "+target+" stopped: cp1: ") {
		t.Fatalf("rotate %s with a timeout of 1ns: %v, want a stop at cp1 in the accept phase:\n%s", target, err, out)
	}
	secrets, err := labtest.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	// The version tells the materials of the accept phase from those before it. A unit that does not
	// run with them would follow it on the line.
	current := fmt.Sprintf("materials: cluster %s, store version %d", clusterName, secrets.StoreVersion)
	if got := c.materialsLine(t, "cp1"); got == current {
		t.Fatalf("the stopped rotation delivered cp1 its materials: %s", got)
	}

	changeAddon(t, "second", "third")
	// Only a control plane applies the object, so w1 keeps its config.
	out, err = labtest.ChalkctlAt(t, nil, c.file, "config", "apply", "cp1")
	if err != nil {
		t.Fatalf("config apply of the changed Addon document and materials: %v\n%s", err, out)
	}
	if !strings.Contains(out, "cp1: config 0 added, 0 removed, 1 changed") {
		t.Errorf("config apply did not deliver the changed Addon document:\n%s", out)
	}
	// chalkctl prints this when it delivers materials on their own.
	if strings.Contains(out, "materials cp1") {
		t.Errorf("config apply delivered the materials apart from the Addon document:\n%s", out)
	}
	if got := c.materialsLine(t, "cp1"); got != current {
		t.Errorf("cp1's status after the delivery has %q, want %q", got, current)
	}
	labtest.WaitFor(t, 2*time.Minute, "the object of the Addon document delivered with materials", func() error { return c.addonApplied(t, "third") })
	labtest.WaitFor(t, 3*time.Minute, "cp1 and w1 Ready", func() error { return nodesReady(t.Context(), c.cs, "cp1", "w1") })
	c.status(t)
}

// materialsLine returns the line of the node's status about its materials. It has the version of
// the secrets file they are from and the units that do not run with them, such as an agent that was
// not restarted since they changed.
func (c *kubernetesCluster) materialsLine(t *testing.T, node string) string {
	t.Helper()
	out, err := labtest.ChalkctlAt(t, nil, c.file, "status", node)
	if err != nil {
		t.Fatalf("status of %s: %v\n%s", node, err, out)
	}
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "materials: ") {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("the status of %s has no line about its materials:\n%s", node, out)
	return ""
}

// rotations finishes the rotation of the service-account key that the phase stopped-rotation left,
// and then rotates the Kubernetes CAs. chalkctl rotate runs all phases without a pause.
func (c *kubernetesCluster) rotations(t *testing.T) {
	c.rotateServiceAccountKey(t)
	c.rotateCAs(t)
}

// rotateServiceAccountKey resumes the rotation of the service-account key. cp1 already holds the
// materials of the accept phase. It goes through switch and refresh, and the add-ons restart. The
// finish waits for its guards, one of which is the token lifetime. --finish-now removes the old key
// without that wait. A token signed by the old key is accepted until the finish and refused after
// it. One signed by the new key is accepted.
func (c *kubernetesCluster) rotateServiceAccountKey(t *testing.T) {
	old := c.saToken(t)
	if err := c.tokenAuthenticates(t, old); err != nil {
		t.Fatalf("a token of the old key before the switch: %v", err)
	}
	target := clusterName + "/serviceAccountKey"
	out, err := labtest.ChalkctlAt(t, nil, c.file, "rotate", target, "--resume")
	if err != nil {
		t.Fatalf("rotate %s --resume: %v\n%s", target, err, out)
	}
	for _, line := range []string{"components-current on cp1: OK", "restart-addons on cp1: OK", "the finish waits for", "  finishAfter: ", "--finish-now finishes it now."} {
		if !strings.Contains(out, line) {
			t.Errorf("rotate %s --resume did not print %q:\n%s", target, line, out)
		}
	}
	if err := c.tokenAuthenticates(t, old); err != nil {
		t.Errorf("a token of the old key before the finish: %v", err)
	}
	out, err = labtest.ChalkctlAt(t, nil, c.file, "rotate", target, "--finish-now")
	if err != nil {
		t.Fatalf("rotate %s --finish-now: %v\n%s", target, err, out)
	}
	if !strings.Contains(out, "is finished") {
		t.Errorf("rotate %s --finish-now did not finish:\n%s", target, out)
	}
	labtest.WaitFor(t, 5*time.Minute, "the old key's token refused and the new key's accepted", func() error {
		if err := c.tokenAuthenticates(t, old); !apierrors.IsUnauthorized(err) {
			return fmt.Errorf("the old key's token: %v, want unauthorized", err)
		}
		return c.tokenAuthenticates(t, c.saToken(t))
	})
}

// rotateCAs rotates the Kubernetes CAs. A kubeconfig written before the rotation trusts only the
// old CA. It still reaches the API server after the switch, because the API server then serves the
// new CA cross-signed by the old one.
//
// The finish waits for that kubeconfig, which chalkctl has recorded as derived from the Kubernetes
// CA, and for the server pod, which read the old CA when it started. Once the kubeconfig is written
// again and the pod is deleted, --resume finishes the rotation. The new kubeconfig then reaches the
// API server.
//
// On the way to the finish, an add-on that cannot roll out holds the accept, as
// rotatePastBrokenAddon describes.
func (c *kubernetesCluster) rotateCAs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	c.cs = c.adminClient(t, path)
	target := clusterName + "/cas"
	out := c.rotatePastBrokenAddon(t, target)
	for _, line := range []string{"restart-addons on cp1: OK", "renew-kubelet-serving on w1: OK", "the finish waits for", "  outputs: ", path,
		"podsTrustCA (pods-trust-ca on cp1): DENIED", "default/server", "--resume finishes the rotation"} {
		if !strings.Contains(out, line) {
			t.Errorf("rotate %s did not print %q:\n%s", target, line, out)
		}
	}
	if _, err := c.cs.Discovery().ServerVersion(); err != nil {
		t.Errorf("the kubeconfig of the old Kubernetes CA after the switch: %v", err)
	}
	if err := c.cs.CoreV1().Pods("default").Delete(t.Context(), "server", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.cs = c.adminClient(t, path)
	labtest.WaitFor(t, 5*time.Minute, "the finish of "+target, func() error {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "rotate", target, "--resume")
		if err != nil {
			return fmt.Errorf("rotate %s --resume: %w\n%s", target, err, out)
		}
		if !strings.Contains(out, "is finished") {
			return errors.New(out)
		}
		return nil
	})
	labtest.WaitFor(t, 5*time.Minute, "the new kubeconfig reaching the API server", func() error {
		_, err := c.cs.Discovery().ServerVersion()
		return err
	})
}

// saToken requests a token of the default service account of the namespace default.
func (c *kubernetesCluster) saToken(t *testing.T) string {
	t.Helper()
	tr, err := c.cs.CoreV1().ServiceAccounts("default").CreateToken(t.Context(), "default", &authenticationv1.TokenRequest{}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return tr.Status.Token
}

// tokenAuthenticates asks the API server whose token it is. It returns an error if the API server
// refuses the token.
func (c *kubernetesCluster) tokenAuthenticates(t *testing.T, token string) error {
	t.Helper()
	cfg := rest.AnonymousClientConfig(c.cfg)
	cfg.BearerToken = token
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	_, err = cs.AuthenticationV1().SelfSubjectReviews().Create(t.Context(), &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	return err
}

// rotateCAs rotates the Kubernetes CAs of the three control planes and checks that every API server
// accepts a kubeconfig of the new CA.
//
// Only the leading controller-manager publishes kube-root-ca.crt, so the add-ons may restart only
// when every controller-manager runs on the phase's CAs. That is in the last control plane's turn,
// once in each of the accept, the switch and the finish.
//
// No pod that mounts kube-root-ca.crt is left from before the rotation, so it finishes without
// --finish-now. All the add-ons' pods have then started during the rotation.
func (c *haCluster) rotateCAs(t *testing.T) {
	ctx := t.Context()
	target := clusterName + "/cas"
	begin := time.Now()
	out, err := labtest.ChalkctlAt(t, nil, c.file, "rotate", target)
	if err != nil {
		t.Fatalf("rotate %s: %v\n%s", target, err, out)
	}
	t.Logf("the rotation took %v", time.Since(begin).Round(time.Second))
	last := haNodes[len(haNodes)-1]
	if n := strings.Count(out, "hooks[0] restart-addons on "+last+": OK"); n != 3 {
		t.Errorf("rotate %s restarted the add-ons on %s %d times, want once in each of the accept, the switch and the finish:\n%s", target, last, n, out)
	}
	for _, name := range haNodes[:len(haNodes)-1] {
		if strings.Contains(out, "restart-addons on "+name) {
			t.Errorf("rotate %s restarted the add-ons on %s, which is not the last control plane in turn:\n%s", target, name, out)
		}
	}
	if !strings.Contains(out, "is finished") {
		t.Fatalf("rotate %s did not finish:\n%s", target, out)
	}
	c.makeClients(t)
	cs := c.clients["cp1"]
	labtest.WaitFor(t, 5*time.Minute, "the add-ons' pods running, started during the rotation", func() error {
		pods, err := cs.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		for _, p := range pods.Items {
			// Skip the control plane's static pods, which do not mount kube-root-ca.crt. Their
			// mirror pods are owned by their Node.
			if len(p.OwnerReferences) == 0 || p.OwnerReferences[0].Kind == "Node" {
				continue
			}
			if p.Status.Phase != corev1.PodRunning || p.Status.StartTime == nil || p.Status.StartTime.Time.Before(begin) {
				return fmt.Errorf("%s/%s is %s, started %v, before the rotation began at %v", p.Namespace, p.Name, p.Status.Phase, p.Status.StartTime, begin)
			}
		}
		return nil
	})
	for _, name := range haNodes {
		if _, err := c.clients[name].Discovery().ServerVersion(); err != nil {
			t.Errorf("the kubeconfig of the new Kubernetes CA at %s's API server: %v", name, err)
		}
	}
	c.checkHealthy(t)
}
