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

// rotations rotates the service-account key and then the Kubernetes CAs with chalkctl rotate, which
// runs all phases without a pause.
func (c *kubernetesCluster) rotations(t *testing.T) {
	c.rotateServiceAccountKey(t)
	c.rotateCAs(t)
}

// rotateServiceAccountKey rotates the service-account key. cp1 goes through accept, switch and
// refresh, and the add-ons restart. The finish waits for its guards, one of which is the token
// lifetime. --finish-now removes the old key without that wait. A token signed by the old key is
// accepted until the finish and refused after it. One signed by the new key is accepted.
func (c *kubernetesCluster) rotateServiceAccountKey(t *testing.T) {
	old := c.saToken(t)
	if err := c.tokenAuthenticates(t, old); err != nil {
		t.Fatalf("a token of the old key before the rotation: %v", err)
	}
	target := clusterName + "/serviceAccountKey"
	out, err := labtest.ChalkctlAt(t, nil, c.file, "rotate", target)
	if err != nil {
		t.Fatalf("rotate %s: %v\n%s", target, err, out)
	}
	for _, line := range []string{"components-current on cp1: OK", "restart-addons on cp1: OK", "the finish waits for", "  finishAfter: ", "--finish-now finishes it now."} {
		if !strings.Contains(out, line) {
			t.Errorf("rotate %s did not print %q:\n%s", target, line, out)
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
