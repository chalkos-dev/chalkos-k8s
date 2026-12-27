// Package agenttest holds the fixtures for the tests of the Kubernetes flavor, and for chalkd's own
// tests that run it: a node's Kubernetes files, materials and CAs, and stand-ins for the
// preparation, the API server's Node and chalkd.
package agenttest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets/k8ssecretstest"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// ClusterCA is the cluster CA of cluster lab, which every test node trusts.
var ClusterCA = sync.OnceValues(func() (pki.CertKey, error) { return pki.NewClusterCA("lab", time.Now()) })

// Image is the image.json of a Kubernetes image with flannel, like the builtin kinds in
// test/fixtures/kinds.
const Image = `{"version": "1.37.1", "cni": "flannel"}`

// Images is the images block of a Cluster document for Image, as a YAML flow mapping on one line.
// Each reference has a digest, so chalkctl prints no warning.
const Images = `{apiServer: "registry.k8s.io/kube-apiserver:v1.37.1@sha256:e190f914a6cc21cab9268485d1ae7282fdeab1315ac64b668aa42d732fd1061d", ` +
	`controllerManager: "registry.k8s.io/kube-controller-manager:v1.37.1@sha256:d470c1b85aebb466e971c06239cc6a31a4ac337a78600cef80375a79a1be1641", ` +
	`scheduler: "registry.k8s.io/kube-scheduler:v1.37.1@sha256:b6e2474a6c20309f0df1e7337364281fda95c6a0722259ba7f032a1e177d3f29", ` +
	`proxy: "registry.k8s.io/kube-proxy:v1.37.1@sha256:b9ae667ed9c160c9d5b66f55e8afec97fc5483a12db0ada5286541b0385cb9f4", ` +
	`etcd: "registry.k8s.io/etcd:3.7.0-0@sha256:6ecefbe2510c4a30573a62a4d6dd175acf881ca67003fcd91849a16df7a724d5", ` +
	`coredns: "registry.k8s.io/coredns/coredns:v1.14.6@sha256:900f9c109f7a33545d3c811516e8376df9019147b750f5ce3e254468769176ea", ` +
	`pause: "registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4", ` +
	`flannel: "ghcr.io/flannel-io/flannel:v0.28.9@sha256:708a2c9c1cfbfe529d1dbb249cb7113af117f3ed26b5e3e4c8ee015e10555204"}`

// nodeIssuer is the node issuer of cluster lab that every test node trusts.
var nodeIssuer = sync.OnceValues(func() (pki.CertKey, error) {
	clusterCA, err := ClusterCA()
	if err != nil {
		return pki.CertKey{}, err
	}
	return pki.NewNodeIssuer(clusterCA, "lab", time.Now())
})

// NodeIssuer returns the node issuer of cluster lab. The cluster CA issued it, and every test node
// trusts it.
func NodeIssuer(t *testing.T) pki.CertKey {
	t.Helper()
	ca, err := nodeIssuer()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// Trust returns the trust bundle of a test node of cluster lab: the cluster CA and NodeIssuer.
func Trust(t *testing.T) *nodev1.TrustBundle {
	t.Helper()
	clusterCA, err := ClusterCA()
	if err != nil {
		t.Fatal(err)
	}
	return &nodev1.TrustBundle{ClusterCa: []byte(clusterCA.Certificate), Cluster: "lab", NodeIssuer: []byte(NodeIssuer(t).Certificate)}
}

// Materials returns a new cluster's materials for a node of the kind and name, with a node issuer
// signed by the cluster CA.
func Materials(t *testing.T, kind, nodeName string) *nodev1.Materials {
	t.Helper()
	return k8ssecretstest.KubernetesMaterials(t, *k8ssecretstest.KubernetesSecrets(t, time.Now()), NodeIssuer(t), kind, nodeName, time.Now())
}

// Secrets returns the materials of Materials as the node reads them.
func Secrets(t *testing.T, kind, nodeName string) kpki.Secrets {
	t.Helper()
	s, err := kpki.ReadSecrets(materials.Reader(Materials(t, kind, nodeName)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// MaterialsOf returns s as the materials of a node of cluster lab.
func MaterialsOf(s kpki.Secrets) *nodev1.Materials {
	ms := &nodev1.Materials{Cluster: "lab", StoreVersion: 1}
	var a k8ssecrets.KubernetesAccepted
	if s.Accepted != nil {
		a = *s.Accepted
	}
	bytesOf := func(list []string) [][]byte {
		var out [][]byte
		for _, v := range list {
			out = append(out, []byte(v))
		}
		return out
	}
	ca := func(name string, ck *pki.CertKey, accepted []string) {
		if ck != nil {
			ms.Materials = append(ms.Materials, &nodev1.Material{Name: name, Type: "x509-ca", Current: []byte(ck.Certificate + ck.Key), Accepted: bytesOf(accepted)})
		}
	}
	ca(kpki.MaterialCA, &s.CA, a.CA)
	ca(kpki.MaterialKubeletServingCA, s.KubeletServingCA, a.KubeletServingCA)
	ca(kpki.MaterialFrontProxyCA, s.FrontProxyCA, a.FrontProxyCA)
	ca(kpki.MaterialEtcdCA, s.EtcdCA, a.EtcdCA)
	if s.Kubelet != nil {
		ms.Materials = append(ms.Materials, &nodev1.Material{Name: kpki.MaterialKubeletClient, Type: "leaf", Leaf: []byte(s.Kubelet.Certificate + s.Kubelet.Key)})
	}
	if s.ServiceAccountKey != "" {
		ms.Materials = append(ms.Materials, &nodev1.Material{Name: kpki.MaterialServiceAccountKey, Type: "signing-key", Current: []byte(s.ServiceAccountKey), Accepted: bytesOf(a.ServiceAccountKeys)})
	}
	if s.EncryptionKey != nil {
		m := &nodev1.Material{Name: kpki.MaterialEncryptionKey, Type: "named-symmetric-key", Current: s.EncryptionKey, CurrentName: s.EncryptionKeyName}
		for _, k := range a.EncryptionKeys {
			data, _ := json.Marshal(materials.NamedKey{Name: k.Name, Key: k.Key})
			m.Accepted = append(m.Accepted, data)
		}
		ms.Materials = append(ms.Materials, m)
	}
	slices.SortFunc(ms.Materials, func(a, b *nodev1.Material) int { return strings.Compare(a.Name, b.Name) })
	return ms
}

// WriteMaterials gives the node the materials the way chalkd grants them to the flavor's units: as
// files material_<name>.<file> in the credentials directory p.Credentials. They replace the ones
// already there.
func WriteMaterials(t *testing.T, p knode.Paths, ms *nodev1.Materials) {
	t.Helper()
	root := t.TempDir()
	state, run := filepath.Join(root, "materials"), filepath.Join(root, "run")
	if err := materials.Write(state, ms); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range ms.GetMaterials() {
		names = append(names, m.GetName())
	}
	if _, err := materials.Grant(run, map[string][]string{"unit": names}, state, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p.Credentials); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Credentials, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(materials.GrantDir(run, "unit"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(materials.GrantDir(run, "unit"), e.Name()), filepath.Join(p.Credentials, "material_"+e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// Paths returns the Kubernetes files of a test node: the flavor's state directory below stateDir,
// the others below root.
func Paths(root, stateDir string) knode.Paths {
	return knode.Paths{
		StateDir:    filepath.Join(stateDir, "k8s"),
		Credentials: filepath.Join(root, "credentials"),
		Cluster:     filepath.Join(root, "etc", "cluster.json"),
		NodeFile:    filepath.Join(root, "run", "node.json"),
		RunDir:      filepath.Join(root, "run", "kubernetes"),
		PKI:         filepath.Join(root, "run", "kubernetes", "pki"),
		KubeletPKI:  filepath.Join(root, "var", "lib", "kubelet", "pki"),
		EtcdData:    filepath.Join(root, "var", "lib", "etcd"),
	}
}

// ImageFile is the image.json of a test node, beside its cluster file.
func ImageFile(p knode.Paths) string { return filepath.Join(filepath.Dir(p.Cluster), "image.json") }

// ClusterFile returns the path where a test node's config loader writes the cluster. The node's
// Kubernetes flavor does not read it unless the test says so.
func ClusterFile(root string) string { return filepath.Join(root, "run", "chalkos", "cluster.json") }

// WriteNode writes the files of node n1 of the kind. The cluster's endpoint is
// https://192.168.100.11:6443. withMaterials also gives the node materials and runs the
// preparation.
func WriteNode(t *testing.T, p knode.Paths, kind string, withMaterials bool) {
	t.Helper()
	write(t, p.Cluster, kubetest.JSON(t, kubetest.Cluster(kind, kubetest.IPv4Only, func(c *k8s.Cluster) {
		c.Endpoint = "https://192.168.100.11:6443"
		c.EndpointAddresses = []netip.Addr{netip.MustParseAddr("192.168.100.11")}
		c.ExtraArgs = map[string]map[string]string{}
	})))
	write(t, p.NodeFile, `{"nodeName": "n1", "hostname": "n1", "nodeIPs": ["192.168.100.11"]}`)
	if withMaterials {
		WriteMaterials(t, p, Materials(t, kind, "n1"))
		if err := prepare(p, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// prepare runs the preparation of the node at 192.168.100.11 with the firewall.
func prepare(p knode.Paths, firewall knode.Firewall) error {
	return knode.State{Paths: p}.Prepare(time.Now(), NodeIP("192.168.100.11"), firewall)
}

// BootID is the boot in which ReadyNode's kubelet reported.
const BootID = "5a3f7c52-6d1e-4b7e-9a57-0f6c2f3f8d11"

// ReadyNode returns a Ready Node with the pod ranges.
func ReadyNode(podCIDRs ...string) *corev1.Node {
	return &corev1.Node{
		Spec: corev1.NodeSpec{PodCIDRs: podCIDRs},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			NodeInfo:   corev1.NodeSystemInfo{BootID: BootID},
		},
	}
}

// NodeIP returns a resolver that finds the address at once.
func NodeIP(ip string) knode.Resolver {
	return func(nodeip.Selector, time.Duration) ([]nodeip.Address, error) {
		return []nodeip.Address{{Interface: "eth0", IP: netip.MustParseAddr(ip)}}, nil
	}
}

// WithoutAddress leaves the node's files as a preparation that found no address leaves them, for
// the given reason. An empty reason stands for a preparation that is still waiting. In both cases
// the node is not marked as prepared.
func WithoutAddress(t *testing.T, p knode.Paths, reason string) {
	t.Helper()
	for _, f := range []string{p.PreparedMarker(), p.NodeIP()} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	if reason != "" {
		write(t, p.PrepareError(), reason+"\n")
	}
}

// OtherKindsMaterials gives the node materials for a different kind of node than its cluster file
// has, and runs the preparation, which refuses them.
func OtherKindsMaterials(t *testing.T, p knode.Paths) {
	t.Helper()
	c, err := k8s.ReadCluster(p.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	other := k8s.KindWorker
	if c.Kind == k8s.KindWorker {
		other = k8s.KindControlPlane
	}
	WriteMaterials(t, p, Materials(t, other, "n1"))
	if err := prepare(p, nil); err == nil {
		t.Fatal("prepared materials of another kind")
	}
}

// ChalkdServing stands in for chalkd: a TLS server that completes handshakes with the node's
// certificate. It returns its address and the certificate's file.
func ChalkdServing(t *testing.T) (addr, cert string) {
	t.Helper()
	self, err := pki.SelfSigned("n1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert = filepath.Join(t.TempDir(), "node.pem")
	write(t, cert, self.Certificate+self.Key)
	pair, err := tls.X509KeyPair([]byte(self.Certificate), []byte(self.Key))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), cert
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Stand-ins for the hooks of a test node's Kubernetes flavor. They contact no cluster.

// NoObjects is a control plane with no objects to apply.
func NoObjects(k8s.Cluster) ([]map[string]any, error) {
	return nil, errors.New("no objects in this test")
}

// AppliedAtOnce is a control plane's loop that applies 19 objects at once.
func AppliedAtOnce(_ context.Context, _ kpki.Secrets, applied func(int)) error {
	applied(19)
	return nil
}

// NodeReady is an API server that reports the node's Node as Ready.
func NodeReady(context.Context) (*corev1.Node, error) { return ReadyNode(), nil }

// NoPods is an API server that lists no pods on the node.
func NoPods(context.Context, string) ([]corev1.Pod, error) { return nil, nil }

// NoEtcdEndpoints is a cluster endpoint at which no API server answers.
func NoEtcdEndpoints(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
	return nil, errors.New("connection refused")
}

// NoClusterAnswers is a cluster endpoint at which no API server answers.
func NoClusterAnswers(context.Context, k8s.Cluster, kpki.Secrets) (bool, error) { return false, nil }

// ControlPlaneCurrent is a control plane that runs with the certificates the node holds.
func ControlPlaneCurrent(context.Context, k8s.Cluster, kpki.Secrets) error { return nil }

// EmptyAPIServer is an API server that keeps no objects.
func EmptyAPIServer(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) {
	return fake.NewClientset(), nil
}

// WithoutFirewall runs the preparation of a node with materials, using a firewall that cannot
// accept VXLAN.
func WithoutFirewall(t *testing.T, p knode.Paths) {
	t.Helper()
	fail := func(knode.Paths) error { return errors.New("accept VXLAN to the node's address: exit status 1") }
	if err := prepare(p, fail); err == nil {
		t.Fatal("prepared without the firewall's VXLAN rule")
	}
}
