package pki

import (
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets/k8ssecretstest"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets/secretstest"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// secretsOf returns the materials of a node of the kind and name, as the node reads them. They are
// cut from k and the node issuer at now.
func secretsOf(t testing.TB, k *k8ssecrets.KubernetesSecrets, nodeIssuer pki.CertKey, kind, node string, now time.Time) Secrets {
	t.Helper()
	s, err := ReadSecrets(materials.Reader(k8ssecretstest.KubernetesMaterials(t, *k, nodeIssuer, kind, node, now)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// controlPlaneSecrets returns a control plane's materials, cut from k and the node issuer.
func controlPlaneSecrets(t testing.TB, k *k8ssecrets.KubernetesSecrets, nodeIssuer pki.CertKey) Secrets {
	t.Helper()
	return secretsOf(t, k, nodeIssuer, kubernetes.KindControlPlane, "cp1", now)
}

// workerSecrets returns a worker's materials, cut from k. Its kubelet's certificate is issued at
// the time at.
func workerSecrets(t testing.TB, k *k8ssecrets.KubernetesSecrets, node string, at time.Time) (Secrets, error) {
	t.Helper()
	return secretsOf(t, k, pki.CertKey{}, kubernetes.KindWorker, node, at), nil
}

// secretsFor returns the materials of a node of the kind in the cluster of s.
func secretsFor(t testing.TB, s *clustersecrets.Secrets, kind, node string, at time.Time) (Secrets, error) {
	t.Helper()
	k, err := k8ssecrets.Of(*s)
	if err != nil {
		return Secrets{}, err
	}
	return secretsOf(t, &k, secretstest.NodeIssuer(t, *s), kind, node, at), nil
}
