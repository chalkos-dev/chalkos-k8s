package pki

import (
	"crypto/x509"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets/k8ssecretstest"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	sdkflavor "github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	sdkmaterials "github.com/chalkos-dev/chalkos/pkg/sdk/materials"
)

// rotating returns secrets in the accept phase of a rotation of kind, and the same rotation after
// its switch.
func rotating(t *testing.T, kind clustersecrets.Target) (accepting, switched *clustersecrets.Secrets) {
	t.Helper()
	s := k8ssecretstest.Kubernetes(t, "lab", now)
	if err := s.BeginRotation(kind, k8ssecretstest.KubernetesDeclarations(), now); err != nil {
		t.Fatal(err)
	}
	after, err := s.Clone()
	if err != nil {
		t.Fatal(err)
	}
	if err := after.RecordApplied(now); err != nil {
		t.Fatal(err)
	}
	if err := after.SwitchRotation(); err != nil {
		t.Fatal(err)
	}
	return &s, &after
}

func fingerprints(t *testing.T, bundle string) []string {
	t.Helper()
	fps, err := pki.Fingerprints(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return fps
}

// TestSharesCarryWhatIsAccepted checks that control-plane shares have every accepted value, and
// worker shares only the Kubernetes and kubelet serving CAs. Both can be read back, and their
// bundles start with the issuing value.
func TestSharesCarryWhatIsAccepted(t *testing.T) {
	accepting, switched := rotating(t, clustersecrets.Target{Cluster: "lab", Name: "cas"})
	for name, s := range map[string]*clustersecrets.Secrets{"accepting": accepting, "switched": switched} {
		k := kubeOf(t, s)
		cp, err := secretsFor(t, s, kubernetes.KindControlPlane, "cp1", now)
		if err != nil {
			t.Fatal(err)
		}
		w, err := secretsFor(t, s, kubernetes.KindWorker, "w1", now)
		if err != nil {
			t.Fatal(err)
		}
		for kind, read := range map[string]Secrets{"control plane": cp, "worker": w} {
			if err := read.Validate(read.Kind(), ""); err != nil {
				t.Fatalf("%s %s: %v", name, kind, err)
			}
			if got := fingerprints(t, read.CABundle()); !slices.Equal(got, fingerprints(t, k.CABundle())) || len(got) != 2 {
				t.Errorf("%s %s: Kubernetes CAs %v", name, kind, got)
			}
			if got := fingerprints(t, read.KubeletServingCABundle()); !slices.Equal(got, fingerprints(t, k.KubeletServingCABundle())) || len(got) != 2 {
				t.Errorf("%s %s: kubelet serving CAs %v", name, kind, got)
			}
		}
		if !slices.Equal(fingerprints(t, cp.EtcdCABundle()), fingerprints(t, k.EtcdCABundle())) || !slices.Equal(fingerprints(t, cp.FrontProxyCABundle()), fingerprints(t, k.FrontProxyCABundle())) {
			t.Errorf("%s: the control plane's etcd or front-proxy CAs differ from the secrets file's", name)
		}
		if w.Accepted == nil || len(w.Accepted.EtcdCA)+len(w.Accepted.FrontProxyCA) > 0 || w.EtcdCABundle() != "" {
			t.Errorf("%s: the worker share accepts %v", name, w.Accepted)
		}
		if issuer, _ := pki.ParseCertificate([]byte(k.CA.Certificate)); w.Kubelet != nil {
			if cert, _ := pki.ParseCertificate([]byte(w.Kubelet.Certificate)); cert.CheckSignatureFrom(issuer) != nil {
				t.Errorf("%s: the worker's kubelet certificate is not the issuing CA's", name)
			}
		}
	}

	for kind := range map[clustersecrets.Target]bool{clustersecrets.Target{Cluster: "lab", Name: "serviceAccountKey"}: true, clustersecrets.Target{Cluster: "lab", Name: "encryptionKey"}: true} {
		s, _ := rotating(t, kind)
		cp, err := secretsFor(t, s, kubernetes.KindControlPlane, "cp1", now)
		if err != nil {
			t.Fatal(err)
		}
		read := cp
		if err := read.Validate(read.Kind(), ""); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		pubs, err := read.ServiceAccountPublicKeys()
		if err != nil {
			t.Fatal(err)
		}
		want, _ := kubeOf(t, s).ServiceAccountPublicKeys()
		if !slices.Equal(pubs, want) || !slices.EqualFunc(read.EncryptionKeys(), kubeOf(t, s).EncryptionKeys(), func(a, b k8ssecrets.EncryptionKey) bool {
			return a.Name == b.Name && string(a.Key) == string(b.Key)
		}) {
			t.Errorf("%s: the share's keys differ from the secrets file's", kind)
		}
	}
}

// TestShareRefusesWhatItMustNotAccept checks the shares a node refuses.
func TestShareRefusesWhatItMustNotAccept(t *testing.T) {
	accepting, _ := rotating(t, clustersecrets.Target{Cluster: "lab", Name: "cas"})
	other := secrets(t)
	for name, edit := range map[string]func(cp, w *Secrets){
		"a worker accepting an etcd CA": func(_, w *Secrets) { w.Accepted.EtcdCA = []string{other.EtcdCA.Certificate} },
		"a worker with an encryption key name": func(_, w *Secrets) {
			w.EncryptionKeyName = "chalkos-2"
		},
		"a control plane accepting its issuing CA": func(cp, _ *Secrets) { cp.Accepted.CA = []string{cp.CA.Certificate} },
		"an accepted CA holding a key":             func(cp, _ *Secrets) { cp.Accepted.CA = []string{other.CA.Certificate + other.CA.Key} },
		"two encryption keys of one name": func(cp, _ *Secrets) {
			cp.Accepted.EncryptionKeys = []k8ssecrets.EncryptionKey{{Name: kubeOf(t, accepting).EncryptionKeyName, Key: other.EncryptionKey}}
		},
		"an accepted encryption key that is short": func(cp, _ *Secrets) {
			cp.Accepted.EncryptionKeys = []k8ssecrets.EncryptionKey{{Name: "old", Key: []byte("short")}}
		},
	} {
		cp, err := secretsFor(t, accepting, kubernetes.KindControlPlane, "cp1", now)
		if err != nil {
			t.Fatal(err)
		}
		w, err := secretsFor(t, accepting, kubernetes.KindWorker, "w1", now)
		if err != nil {
			t.Fatal(err)
		}
		edit(&cp, &w)
		cpErr, wErr := cp.Validate(cp.Kind(), ""), w.Validate(w.Kind(), "")
		if cpErr == nil && wErr == nil {
			t.Errorf("%s: accepted", name)
		}
		for _, err := range []error{cpErr, wErr} {
			if err != nil && strings.Contains(err.Error(), "PRIVATE KEY") {
				t.Errorf("%s: the error holds a key", name)
			}
		}
	}
}

// TestControlPlaneFilesHoldBundles checks that the control plane's components get every accepted CA
// and key, starting with the issuing one. Their certificates come from the issuing CAs, and the
// controller-manager signs only with these.
func TestControlPlaneFilesHoldBundles(t *testing.T) {
	accepting, switched := rotating(t, clustersecrets.Target{Cluster: "lab", Name: "cas"})
	for name, s := range map[string]*clustersecrets.Secrets{"accepting": accepting, "switched": switched} {
		k := kubeOf(t, s)
		cp, _ := secretsFor(t, s, kubernetes.KindControlPlane, "cp1", now)
		files, err := ControlPlane(cp, testCluster(), testNode, now)
		if err != nil {
			t.Fatal(err)
		}
		for file, bundle := range map[string]string{FileCA: k.CABundle(), FileFrontProxyCA: k.FrontProxyCABundle(), FileEtcdCA: k.EtcdCABundle(), FileKubeletServingCA: k.KubeletServingCABundle()} {
			if got := fingerprints(t, string(files[file])); !slices.Equal(got, fingerprints(t, bundle)) || len(got) != 2 {
				t.Errorf("%s: %s holds %v", name, file, got)
			}
		}
		if string(files[FileCASigning]) != k.CA.Certificate || string(files[FileKubeletServingCASigning]) != k.KubeletServingCA.Certificate ||
			string(files[FileKubeletServingCAKey]) != k.KubeletServingCA.Key {
			t.Errorf("%s: the controller-manager does not sign with the issuing CAs alone", name)
		}
		for file, ca := range map[string]pki.CertKey{FileAPIServer: k.CA, FileEtcdServer: k.EtcdCA, FileFrontProxyClient: k.FrontProxyCA} {
			issuer, _ := pki.ParseCertificate([]byte(ca.Certificate))
			if leaf(t, files, file).CheckSignatureFrom(issuer) != nil {
				t.Errorf("%s: %s is not the issuing CA's", name, file)
			}
		}
		for _, file := range Kubeconfigs {
			var kc struct {
				Clusters []struct {
					Cluster struct {
						CA []byte `json:"certificate-authority-data"`
					} `json:"cluster"`
				} `json:"clusters"`
			}
			if err := json.Unmarshal(files[file], &kc); err != nil {
				t.Fatal(err)
			}
			if string(kc.Clusters[0].Cluster.CA) != k.CABundle() {
				t.Errorf("%s: %s does not trust both CAs", name, file)
			}
		}
	}

	_, switchedKey := rotating(t, clustersecrets.Target{Cluster: "lab", Name: "serviceAccountKey"})
	cp, _ := secretsFor(t, switchedKey, kubernetes.KindControlPlane, "cp1", now)
	files, err := ControlPlane(cp, testCluster(), testNode, now)
	if err != nil {
		t.Fatal(err)
	}
	pubs, _ := kubeOf(t, switchedKey).ServiceAccountPublicKeys()
	if string(files[FileServiceAccountPub]) != strings.Join(pubs, "") || len(pubs) != 2 || string(files[FileServiceAccountKey]) != kubeOf(t, switchedKey).ServiceAccountKey {
		t.Error("the API server does not accept both service-account keys, or signs with another")
	}

	acceptingEnc, switchedEnc := rotating(t, clustersecrets.Target{Cluster: "lab", Name: "encryptionKey"})
	for name, s := range map[string]*clustersecrets.Secrets{"accepting": acceptingEnc, "switched": switchedEnc} {
		cp, _ := secretsFor(t, s, kubernetes.KindControlPlane, "cp1", now)
		files, err := ControlPlane(cp, testCluster(), testNode, now)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := ParseEncryptionConfig(files[FileEncryptionConfig])
		if err != nil {
			t.Fatal(err)
		}
		var got, want []string
		for _, key := range keys {
			got = append(got, key.Name+"="+key.Fingerprint())
		}
		for _, key := range kubeOf(t, s).EncryptionKeys() {
			want = append(want, key.Name+"="+key.Fingerprint())
		}
		if !slices.Equal(got, want) || len(got) != 2 {
			t.Errorf("%s: the encryption configuration's keys are %v, want %v", name, got, want)
		}
	}
	if _, err := ParseEncryptionConfig([]byte(`{"secret": "c2VjcmV0"`)); err == nil || strings.Contains(err.Error(), "c2Vj") {
		t.Errorf("a broken configuration: %v", err)
	}
}

// While a rotation of the Kubernetes CAs is between its switch and its finish, the API server sends
// a cross certificate after its own. This is the new Kubernetes CA, signed by the old one. A client
// that trusts only the old CA can then verify the API server. Before the switch, the old CA issues
// the API server's certificate, and no cross certificate is sent. After the finish there is none
// either.
func TestAPIServerServesTheCrossCertificate(t *testing.T) {
	s := k8ssecretstest.Kubernetes(t, "lab", now)
	old := x509.NewCertPool()
	old.AppendCertsFromPEM([]byte(s.Materials[MaterialCA].Current.Certificate))
	d := k8ssecretstest.KubernetesDeclarations()
	if err := s.BeginRotation(clustersecrets.Target{Cluster: "lab", Name: "cas"}, d, now); err != nil {
		t.Fatal(err)
	}
	// served returns the API server's chain, as issued from s for the control plane cp1.
	served := func(phase string) []*x509.Certificate {
		t.Helper()
		ms, err := sdkmaterials.Cut(s, d, sdkmaterials.Node{Name: "cp1", Role: sdkflavor.Role{Names: []string{kubernetes.KindControlPlane}, Coordinator: true}}, now)
		if err != nil {
			t.Fatal(err)
		}
		cp, err := ReadSecrets(materials.Reader(ms))
		if err != nil {
			t.Fatal(err)
		}
		files, err := ControlPlane(cp, testCluster(), testNode, now)
		if err != nil {
			t.Fatal(err)
		}
		chain, err := pki.ParseBundle(string(files[FileAPIServer]))
		if err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
		return chain
	}
	verifies := func(chain []*x509.Certificate) bool {
		intermediates := x509.NewCertPool()
		for _, c := range chain[1:] {
			intermediates.AddCert(c)
		}
		_, err := chain[0].Verify(x509.VerifyOptions{Roots: old, Intermediates: intermediates, CurrentTime: now})
		return err == nil
	}
	if chain := served("accept"); len(chain) != 1 || !verifies(chain) {
		t.Errorf("in the accept phase the API server serves %d certificates, verified by the old CA: %v", len(chain), verifies(chain))
	}
	for _, step := range []func() error{func() error { return s.RecordApplied(now) }, s.SwitchRotation} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if chain := served("switch"); len(chain) != 2 || !verifies(chain) {
		t.Errorf("after the switch the API server serves %d certificates, verified by the old CA: %v", len(chain), verifies(chain))
	}
	for _, step := range []func() error{func() error { return s.RecordApplied(now) }, s.RefreshRotation, func() error { return s.RecordApplied(now) }, s.FinishRotation} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if chain := served("finish"); len(chain) != 1 || verifies(chain) {
		t.Errorf("in the finish phase the API server serves %d certificates, verified by the old CA: %v", len(chain), verifies(chain))
	}
}
