package e2e

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// The cluster registry of the test:
//   - clusterRegistryPort is the cluster registry's port on cp1, which the lab file forwards.
//   - clusterRegistryHost is the host the cluster registry mirrors. It does not resolve and has no
//     Mirror, so its images can only come from the cluster registry.
//   - clusterRegistryImage is the image the test pushes there.
const (
	clusterRegistryPort  = 5000
	clusterRegistryHost  = "cluster-registry.chalkos.test"
	clusterRegistryRepo  = clusterRegistryHost + "/e2e/busybox"
	clusterRegistryImage = clusterRegistryRepo + ":1.37.0"
)

// freedRE matches the line of registry-gc for cp1 if it freed anything.
var freedRE = regexp.MustCompile(`(?m)^cp1: freed [1-9][0-9]* bytes$`)

// registry uses the cluster registry on cp1 the way an operator does:
//   - It pushes busybox through the forwarded port with an admin's client file, as with skopeo.
//   - It finds the image with registry-list and in cp1's diagnostic.
//   - It runs the image in a pod on w1, whose containerd pulls it from cp1.
//   - It deletes the image with registry-delete and frees its blobs with registry-gc.
func (c *kubernetesCluster) registry(t *testing.T) {
	ctx := t.Context()
	digest := c.pushToClusterRegistry(t)

	out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "registry-list", "--cluster", clusterName)
	if err != nil || !regexp.MustCompile(`(?m)^cp1 +`+regexp.QuoteMeta(clusterRegistryRepo)+` +1\.37\.0 +`+digest+`$`).MatchString(out) {
		t.Errorf("registry-list: %v\n%s", err, out)
	}
	if out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "diag", "cp1", "k8s-registry"); err != nil || !strings.Contains(out, clusterRegistryRepo) {
		t.Errorf("the catalog of cp1's cluster registry: %v\n%s", err, out)
	}

	pods := c.cs.CoreV1().Pods("default")
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster-registry"},
		Spec: corev1.PodSpec{
			NodeSelector:  map[string]string{"kubernetes.io/hostname": "w1"},
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{{Name: "busybox", Image: clusterRegistryImage, Command: []string{"true"}}},
		},
	}
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	labtest.WaitFor(t, 5*time.Minute, "the pod of the cluster registry's image succeeding on w1", func() error {
		p, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p.Status.Phase != corev1.PodSucceeded {
			return fmt.Errorf("the pod is %s: %v", p.Status.Phase, p.Status.ContainerStatuses)
		}
		return nil
	})

	if out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "registry-delete", "--cluster", clusterName, "--image", clusterRegistryImage); err != nil ||
		!strings.Contains(out, "cp1: deleted "+clusterRegistryRepo+"@"+digest+" and its tags") || !strings.Contains(out, "w1: serves no cluster registry") {
		t.Errorf("registry-delete: %v\n%s", err, out)
	}
	if out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "registry-gc", "--cluster", clusterName); err != nil || !freedRE.MatchString(out) {
		t.Errorf("registry-gc: %v\n%s", err, out)
	}
	if out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "registry-list", "--cluster", clusterName); err != nil || strings.Contains(out, clusterRegistryRepo) {
		t.Errorf("registry-list after the deletion: %v\n%s", err, out)
	}
}

// pushToClusterRegistry pushes the busybox layout from CHALKLAB_K8S_IMAGES to cp1's cluster
// registry as clusterRegistryImage, with the certificate of a new admin client, and returns its
// digest. The connection goes through the forwarded port, but cp1's node certificate is verified
// for the endpoint 192.168.100.11, with the client's cluster CA.
func (c *kubernetesCluster) pushToClusterRegistry(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "certs")
	if out, err := labtest.Chalkctl(t, "client", "new", "--name", "e2e-registry", "--role", "admin", "--certs-dir", dir, "--secrets", os.Getenv("CHALKLAB_SECRETS")); err != nil {
		t.Fatalf("client new: %v\n%s", err, out)
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.cert"), filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca)
	transport := &http.Transport{TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: roots, ServerName: "192.168.100.11"}}

	index, err := layout.ImageIndexFromPath(busyboxLayout(t))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	img, err := index.Image(manifest.Manifests[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.NewTag(fmt.Sprintf("127.0.0.1:%d/%s", c.registryPort, clusterRegistryImage))
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img, remote.WithTransport(transport)); err != nil {
		t.Fatalf("push %s: %v", ref, err)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d.String()
}

// busyboxLayout returns the OCI layout of busybox listed in CHALKLAB_K8S_IMAGES.
func busyboxLayout(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("CHALKLAB_K8S_IMAGES"))
	if err != nil {
		t.Fatal(err)
	}
	var images map[string]string
	if err := json.Unmarshal(data, &images); err != nil {
		t.Fatal(err)
	}
	for ref, dir := range images {
		if strings.HasPrefix(ref, "docker.io/library/busybox:1.37.0") {
			return dir
		}
	}
	t.Fatal("CHALKLAB_K8S_IMAGES holds no busybox")
	return ""
}
