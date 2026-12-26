package pki

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets/k8ssecretstest"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki/pkitest"
	sdkflavor "github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	sdkmaterials "github.com/chalkos-dev/chalkos/pkg/sdk/materials"
)

// The files that ControlPlane issued fit until something they are made from changes or a
// certificate expires.
func TestCheckControlPlane(t *testing.T) {
	const (
		doesNotVerify = "it does not verify against the issuing CA"
		namesChanged  = "the names it is issued for changed"
		usagesChanged = "its usages or groups changed"
	)
	k := secrets(t)
	// etcdClient replaces the API server's client certificate for etcd with one of the same CA.
	etcdClient := func(l pki.Leaf) func(files map[string][]byte) {
		return func(files map[string][]byte) {
			ck, err := pki.IssueLeaf(k.EtcdCA, l, now)
			if err != nil {
				t.Fatal(err)
			}
			files[FileAPIServerEtcdClient], files[FileAPIServerEtcdClientKey] = []byte(ck.Certificate), []byte(ck.Key)
		}
	}
	for name, tc := range map[string]struct {
		files   func(files map[string][]byte)
		secrets func(s *Secrets)
		cluster func(c *kubernetes.Cluster)
		node    func(n *kubernetes.Node)
		// after is the time since the files were issued.
		after time.Duration
		// want is how the error starts. Empty means that the files fit.
		want string
	}{
		"nothing changed": {},
		"what no file is made from": {
			cluster: func(c *kubernetes.Cluster) {
				c.ExtraArgs = map[string]map[string]string{"kube-scheduler": {"v": "2"}}
				c.Images.KubeAPIServer = "registry.example/kube-apiserver:v1.99.0"
			},
			node: func(n *kubernetes.Node) { n.Labels = map[string]string{"zone": "b"} },
		},

		// A certificate that is only due for renewal fits. chalkd renews it.
		"due for renewal": {after: pki.LeafValidity * 5 / 6},
		"expired":         {after: pki.LeafValidity + time.Second, want: "apiserver.crt: " + doesNotVerify},
		"not valid yet":   {after: -2 * time.Hour, want: "apiserver.crt: " + doesNotVerify},

		"another endpoint": {
			cluster: func(c *kubernetes.Cluster) { c.Endpoint = "https://other.lab.example:6443" },
			want:    "apiserver.crt: " + namesChanged,
		},
		"another VIP": {
			cluster: func(c *kubernetes.Cluster) { c.VIP.Addresses = []netip.Addr{netip.MustParseAddr("10.0.0.99")} },
			want:    "apiserver.crt: " + namesChanged,
		},
		"another domain": {
			cluster: func(c *kubernetes.Cluster) { c.Domain = "other.local" },
			want:    "apiserver.crt: " + namesChanged,
		},
		"another primary family": {
			cluster: func(c *kubernetes.Cluster) { c.IPFamilies = []nodeip.Family{nodeip.IPv6, nodeip.IPv4} },
			want:    "apiserver.crt: " + namesChanged,
		},
		"an address removed": {
			node: func(n *kubernetes.Node) { n.Addresses = n.Addresses[:1] },
			want: "apiserver.crt: " + namesChanged,
		},

		"another issuing CA": {
			secrets: func(s *Secrets) { s.EtcdCA = &secrets(t).EtcdCA },
			want:    "apiserver-etcd-client.crt: " + doesNotVerify,
		},
		"an issuing CA that is only accepted now": {
			secrets: func(s *Secrets) {
				s.Accepted = &k8ssecrets.KubernetesAccepted{EtcdCA: []string{s.EtcdCA.Certificate}}
				s.EtcdCA = &secrets(t).EtcdCA
			},
			want: "apiserver-etcd-client.crt: " + doesNotVerify,
		},
		"another accepted CA": {
			secrets: func(s *Secrets) {
				s.Accepted = &k8ssecrets.KubernetesAccepted{FrontProxyCA: []string{secrets(t).FrontProxyCA.Certificate}}
			},
			want: "front-proxy-ca.crt changed",
		},
		"another service-account key": {
			secrets: func(s *Secrets) { s.ServiceAccountKey = secrets(t).ServiceAccountKey },
			want:    "sa.key changed",
		},
		"another encryption key": {
			secrets: func(s *Secrets) { s.EncryptionKey = secrets(t).EncryptionKey },
			want:    "encryption.json changed",
		},

		"no files": {
			files: func(files map[string][]byte) { clear(files) },
			want:  "apiserver.crt: no PEM certificate",
		},
		"a missing key": {
			files: func(files map[string][]byte) { delete(files, FileEtcdPeerKey) },
			want:  "etcd/peer.crt: no PEM private key",
		},
		"the key of another certificate": {
			files: func(files map[string][]byte) { files[FileEtcdPeerKey] = files[FileEtcdServerKey] },
			want:  "etcd/peer.crt: private key does not belong to the certificate",
		},
		"a truncated certificate": {
			files: func(files map[string][]byte) { files[FileEtcdPeer] = files[FileEtcdPeer][:100] },
			want:  "etcd/peer.crt: no PEM certificate",
		},
		"a truncated kubeconfig": {
			files: func(files map[string][]byte) { files[FileSchedulerConfig] = files[FileSchedulerConfig][:100] },
			want:  "scheduler.kubeconfig: parse the kubeconfig",
		},
		"another certificate in the chain": {
			files: func(files map[string][]byte) { files[FileAPIServer] = append(files[FileAPIServer], files[FileCA]...) },
			want:  "apiserver.crt changed",
		},
		"a missing CA": {
			files: func(files map[string][]byte) { delete(files, FileKubeletServingCA) },
			want:  "kubelet-serving-ca.crt changed",
		},
		"a file of no use": {
			files: func(files map[string][]byte) { files["etcd/old.crt"] = nil },
			want:  "etcd/old.crt is not one of the control plane's files",
		},
		"another usage": {
			files: etcdClient(pki.Leaf{CommonName: APIServerEtcdClientUser, Server: true}),
			want:  "apiserver-etcd-client.crt: " + usagesChanged,
		},
		"another group": {
			files: etcdClient(pki.Leaf{CommonName: APIServerEtcdClientUser, Organization: []string{MastersGroup}, Client: true}),
			want:  "apiserver-etcd-client.crt: " + usagesChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c, n := controlPlaneSecrets(t, k, pkitest.NodeIssuer(t, now)), testCluster(), testNode
			files, err := ControlPlane(s, c, n, now)
			if err != nil {
				t.Fatal(err)
			}
			if tc.files != nil {
				tc.files(files)
			}
			if tc.secrets != nil {
				tc.secrets(&s)
			}
			if tc.cluster != nil {
				tc.cluster(&c)
			}
			if tc.node != nil {
				tc.node(&n)
			}
			err = CheckControlPlane(files, s, c, n, now.Add(tc.after))
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("the files do not fit: %v", err)
			case tc.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.want)):
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "PRIVATE KEY") {
				t.Error("the error contains a key")
			}
		})
	}
}

// The accept, the switch and the finish of a rotation of the Kubernetes CAs or keys need new files,
// and the files issued in the phase fit. Otherwise the rotation's gate would find the pods current
// on the files of the phase before. A rotation of the cluster CA or the node issuer changes none of
// the files, although a control plane also holds the node issuer.
func TestCheckControlPlaneDuringRotations(t *testing.T) {
	declarations := k8ssecretstest.KubernetesDeclarations()
	controlPlane := sdkmaterials.Node{Name: "cp1", Role: sdkflavor.Role{Names: []string{kubernetes.KindControlPlane}, Coordinator: true}}
	for target, replaces := range map[string]bool{
		"cas":                           true,
		"serviceAccountKey":             true,
		"encryptionKey":                 true,
		clustersecrets.TargetCA:         false,
		clustersecrets.TargetNodeIssuer: false,
	} {
		t.Run(target, func(t *testing.T) {
			rotated := k8ssecretstest.Kubernetes(t, "lab", now)
			// materialsNow are the control plane's materials as chalkctl would deliver them now.
			materialsNow := func() Secrets {
				t.Helper()
				cut, err := sdkmaterials.Cut(rotated, declarations, controlPlane, now)
				if err != nil {
					t.Fatal(err)
				}
				s, err := ReadSecrets(materials.Reader(cut))
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			issue := func() map[string][]byte {
				t.Helper()
				files, err := ControlPlane(materialsNow(), testCluster(), testNode, now)
				if err != nil {
					t.Fatal(err)
				}
				return files
			}
			fits := func(files map[string][]byte) error {
				t.Helper()
				return CheckControlPlane(files, materialsNow(), testCluster(), testNode, now)
			}
			applied := func() error { return rotated.RecordApplied(now) }

			files := issue()
			for _, phase := range []struct {
				name  string
				steps []func() error
				// keeps is whether the files of the phase before still fit in every rotation.
				keeps bool
			}{
				{name: "accept", steps: []func() error{func() error {
					return rotated.BeginRotation(clustersecrets.Target{Cluster: "lab", Name: target}, declarations, now)
				}}},
				{name: "switch", steps: []func() error{applied, rotated.SwitchRotation}},
				{name: "refresh", steps: []func() error{applied, rotated.RefreshRotation}, keeps: true},
				{name: "finish", steps: []func() error{applied, rotated.FinishRotation}},
				{name: "end", steps: []func() error{applied, rotated.EndRotation}, keeps: true},
			} {
				for _, step := range phase.steps {
					if err := step(); err != nil {
						t.Fatalf("%s: %v", phase.name, err)
					}
				}
				keeps := phase.keeps || !replaces
				if err := fits(files); (err == nil) != keeps {
					t.Errorf("%s: the files of the phase before: %v; want them to fit: %v", phase.name, err, keeps)
				}
				if keeps {
					continue
				}
				files = issue()
				if err := fits(files); err != nil {
					t.Errorf("%s: the files issued in the phase do not fit: %v", phase.name, err)
				}
			}
		})
	}
}
