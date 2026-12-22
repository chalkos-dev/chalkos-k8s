// Package k8ssecretstest builds secrets files for tests. They have the materials that the k8s
// images declare. It also builds the materials that a node of such a cluster receives.
package k8ssecretstest

import (
	"encoding/base64"
	"slices"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	sdkflavor "github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	sdkmaterials "github.com/chalkos-dev/chalkos/pkg/sdk/materials"
)

// KubernetesDeclarations returns the k8s images' secrets.json, as declared in
// modules/k8s/secrets.nix. The check declarations-fixture compares it with that of a built image.
func KubernetesDeclarations() *materials.Declarations {
	ca := func(commonName string) materials.Material {
		return materials.Material{Type: materials.X509CA, Subject: &materials.Subject{CommonName: commonName}, Algorithm: "ecdsa-p256", Lifetime: "10y", Group: "cas"}
	}
	crossSigned := func(m materials.Material) materials.Material {
		m.CrossSign = true
		return m
	}
	return &materials.Declarations{
		APIVersion: materials.APIVersion,
		Flavor:     "k8s",
		Materials: map[string]materials.Material{
			"ca":                crossSigned(ca("kubernetes")),
			"frontProxyCA":      ca("front-proxy-ca"),
			"etcdCA":            ca("etcd-ca"),
			"kubeletServingCA":  ca("kubelet-serving-ca"),
			"serviceAccountKey": {Type: materials.SigningKey, Algorithm: "ecdsa-p256"},
			"encryptionKey":     {Type: materials.NamedSymmetricKey, Bytes: 32, NameTemplate: "chalkos-{time}"},
		},
		Leaves: map[string]materials.LeafSpec{
			"kubeletClient": {
				From:     "ca",
				Subject:  materials.Subject{CommonName: "'system:node:' + node.name", Organizations: []string{"system:nodes"}},
				Usages:   []string{"client"},
				Lifetime: "1y",
			},
		},
		Shares: []materials.Share{
			{To: "role.coordinator", Key: []string{"ca", "frontProxyCA", "etcdCA", "kubeletServingCA", "serviceAccountKey", "encryptionKey", materials.NodeIssuer}},
			{To: "!role.coordinator", Trust: []string{"ca", "kubeletServingCA"}, Leaves: []string{"kubeletClient"}},
		},
	}
}

// Kubernetes returns the secrets of a Kubernetes cluster with the name, generated at now: its node
// issuer and the six materials that the Kubernetes images declare.
func Kubernetes(t testing.TB, cluster string, now time.Time) clustersecrets.Secrets {
	t.Helper()
	s, err := clustersecrets.Generate(cluster, "k8s", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(KubernetesDeclarations(), now); err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return s
}

// KubernetesSecrets returns the Kubernetes view of a cluster's materials generated at now. Shares
// can be cut from it.
func KubernetesSecrets(t testing.TB, now time.Time) *k8ssecrets.KubernetesSecrets {
	t.Helper()
	k, err := k8ssecrets.Of(Kubernetes(t, "test", now))
	if err != nil {
		t.Fatal(err)
	}
	return &k
}

// KubernetesMaterials returns the materials that a node of the kind and name receives. They are cut
// at now from the Kubernetes view k and the node issuer, as declared by the Kubernetes images'
// shares.
func KubernetesMaterials(t testing.TB, k k8ssecrets.KubernetesSecrets, nodeIssuer pki.CertKey, kind, node string, now time.Time) *nodev1.Materials {
	t.Helper()
	s := clustersecrets.Secrets{
		Cluster: "lab", Flavor: "k8s",
		NodeIssuer: clustersecrets.Material{Type: materials.X509CA, Current: clustersecrets.Value{Certificate: nodeIssuer.Certificate, Key: nodeIssuer.Key}},
	}
	SetKubernetes(&s, k)
	n := sdkmaterials.Node{Name: node, Role: sdkflavor.Role{Names: []string{kind}}}
	if kind == "controlplane" {
		n.Role.Coordinator = true
	}
	ms, err := sdkmaterials.Cut(s, KubernetesDeclarations(), n, now)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// SetKubernetes writes the Kubernetes view k back into the cluster's materials of s, in place. Each
// material keeps its declaration digest and next value.
//
// A view read during a rotation's accept phase accepts the next value. This is not written back as
// an accepted value, because the material still has it as its next value.
func SetKubernetes(s *clustersecrets.Secrets, k k8ssecrets.KubernetesSecrets) {
	if s.Materials == nil {
		s.Materials = map[string]*clustersecrets.Material{}
	}
	set := func(name string, t materials.Type, current clustersecrets.Value, accepted []clustersecrets.Value) {
		m := s.Materials[name]
		if m == nil {
			m = &clustersecrets.Material{Type: t}
			s.Materials[name] = m
		}
		if m.Next != nil {
			if eff, err := s.Effective(name); err == nil && len(eff.Accepted) > 0 {
				next := eff.Accepted[len(eff.Accepted)-1]
				accepted = slices.DeleteFunc(accepted, func(v clustersecrets.Value) bool {
					return v.Certificate == next.Certificate && v.PublicKey == next.PublicKey && v.Name == next.Name && v.Key == next.Key
				})
			}
		}
		m.Current, m.Accepted = current, accepted
	}
	for _, ca := range []struct {
		name     string
		ca       pki.CertKey
		accepted []string
	}{
		{"ca", k.CA, k.Accepted.CA}, {"frontProxyCA", k.FrontProxyCA, k.Accepted.FrontProxyCA},
		{"etcdCA", k.EtcdCA, k.Accepted.EtcdCA}, {"kubeletServingCA", k.KubeletServingCA, k.Accepted.KubeletServingCA},
	} {
		var accepted []clustersecrets.Value
		for _, a := range ca.accepted {
			accepted = append(accepted, clustersecrets.Value{Certificate: a})
		}
		set(ca.name, materials.X509CA, clustersecrets.Value{Certificate: ca.ca.Certificate, Key: ca.ca.Key}, accepted)
	}
	var accepted []clustersecrets.Value
	for _, a := range k.Accepted.ServiceAccountKeys {
		accepted = append(accepted, clustersecrets.Value{PublicKey: a})
	}
	set("serviceAccountKey", materials.SigningKey, clustersecrets.Value{Key: k.ServiceAccountKey}, accepted)
	accepted = nil
	for _, a := range k.Accepted.EncryptionKeys {
		accepted = append(accepted, clustersecrets.Value{Name: a.Name, Key: base64.StdEncoding.EncodeToString(a.Key)})
	}
	set("encryptionKey", materials.NamedSymmetricKey, clustersecrets.Value{Name: k.EncryptionKeyName, Key: base64.StdEncoding.EncodeToString(k.EncryptionKey)}, accepted)
}
