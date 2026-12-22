package k8ssecrets_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets/k8ssecretstest"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

var now = time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

// The view of a generated cluster is valid and has four distinct CAs, the service account key and
// the encryption key. Writing it back changes nothing.
func TestOf(t *testing.T) {
	s := k8ssecretstest.Kubernetes(t, "lab", now)
	k, err := k8ssecrets.Of(s)
	if err != nil {
		t.Fatal(err)
	}
	for name, ca := range map[string]pki.CertKey{"ca": k.CA, "frontProxyCA": k.FrontProxyCA, "etcdCA": k.EtcdCA, "kubeletServingCA": k.KubeletServingCA} {
		cert, _, err := ca.Parse()
		if err != nil || !cert.IsCA {
			t.Errorf("%s: %v, IsCA %v", name, err, cert != nil && cert.IsCA)
		}
	}
	if len(k.EncryptionKey) != k8ssecrets.EncryptionKeySize || !strings.HasPrefix(k.EncryptionKeyName, "chalkos-") {
		t.Errorf("encryption key %s has %d bytes", k.EncryptionKeyName, len(k.EncryptionKey))
	}
	if err := k.Validate(); err != nil {
		t.Error(err)
	}
	if err := k.ValidateAccepted(); err != nil {
		t.Error(err)
	}
	k8ssecretstest.SetKubernetes(&s, k)
	if again, err := k8ssecrets.Of(s); err != nil || again.CA != k.CA || string(again.EncryptionKey) != string(k.EncryptionKey) {
		t.Errorf("the view written back reads %v, %v", again, err)
	}
}

// A view read during the accept phase of a rotation accepts the next value. After writing it back
// and reading it again, the value is still accepted only once.
func TestSetKubernetesAcceptPhase(t *testing.T) {
	s := k8ssecretstest.Kubernetes(t, "lab", now)
	if err := s.BeginRotation(clustersecrets.Target{Cluster: "lab", Name: "encryptionKey"}, k8ssecretstest.KubernetesDeclarations(), now); err != nil {
		t.Fatal(err)
	}
	k, err := k8ssecrets.Of(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Accepted.EncryptionKeys) != 1 {
		t.Fatalf("the accept phase accepts %d encryption keys, want the next one", len(k.Accepted.EncryptionKeys))
	}
	k8ssecretstest.SetKubernetes(&s, k)
	again, err := k8ssecrets.Of(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Accepted.EncryptionKeys) != 1 {
		t.Errorf("written back, the view accepts %d encryption keys, want 1", len(again.Accepted.EncryptionKeys))
	}
	if err := again.ValidateAccepted(); err != nil {
		t.Error(err)
	}
}

// Reading a cluster without the materials fails.
func TestOfWithoutMaterials(t *testing.T) {
	s, err := clustersecrets.Generate("edge", "k8s", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k8ssecrets.Of(s); err == nil || !strings.Contains(err.Error(), "holds no Kubernetes materials") {
		t.Errorf("a cluster without materials: %v", err)
	}
}

// Validate refuses a certificate that is not a CA, a short encryption key, a bad service account
// key and a CA used twice. Its errors never print a key.
func TestValidateRefuses(t *testing.T) {
	leaf, err := pki.SelfSigned("leaf", now)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(k *k8ssecrets.KubernetesSecrets){
		"etcd CA not a CA":     func(k *k8ssecrets.KubernetesSecrets) { k.EtcdCA = leaf },
		"short encryption key": func(k *k8ssecrets.KubernetesSecrets) { k.EncryptionKey = k.EncryptionKey[:16] },
		"service account key":  func(k *k8ssecrets.KubernetesSecrets) { k.ServiceAccountKey = "not a key" },
		"shared CA":            func(k *k8ssecrets.KubernetesSecrets) { k.EtcdCA = k.CA },
	} {
		k := k8ssecretstest.KubernetesSecrets(t, now)
		edit(k)
		err := k.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Errorf("%s: the error holds a key: %v", name, err)
		}
	}
}
