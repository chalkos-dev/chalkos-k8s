// Package k8ssecrets reads the k8s flavor's materials of a cluster from a secrets file, in the form
// the Kubernetes code uses. They are its four CAs, the service account key and the encryption key,
// together with the older or newer values that are still accepted during a rotation.
package k8ssecrets

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"

	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// EncryptionKeySize is the size in bytes of the key with which the API server encrypts secrets at
// rest (secretbox).
const EncryptionKeySize = 32

// flavorKubernetes is the flavor of the clusters whose materials this package reads.
const flavorKubernetes = "k8s"

// The Kubernetes flavor's materials, as its images declare them.
const (
	materialCA                = "ca"
	materialFrontProxyCA      = "frontProxyCA"
	materialEtcdCA            = "etcdCA"
	materialKubeletServingCA  = "kubeletServingCA"
	materialServiceAccountKey = "serviceAccountKey"
	materialEncryptionKey     = "encryptionKey"
)

// kubernetesMaterials are the Kubernetes flavor's materials and their types.
var kubernetesMaterials = map[string]materials.Type{
	materialCA:                materials.X509CA,
	materialFrontProxyCA:      materials.X509CA,
	materialEtcdCA:            materials.X509CA,
	materialKubeletServingCA:  materials.X509CA,
	materialServiceAccountKey: materials.SigningKey,
	materialEncryptionKey:     materials.NamedSymmetricKey,
}

// KubernetesSecrets are the secrets of a Kubernetes cluster's control plane, in the form the
// Kubernetes code uses. They are a view of the cluster's materials: Of reads it, and
// k8ssecretstest.SetKubernetes writes it back.
type KubernetesSecrets struct {
	// CA issues the API server's certificate and the client certificates of kubelets and other
	// clients.
	CA pki.CertKey `json:"ca"`
	// FrontProxyCA issues the certificate the API server presents to aggregated API servers.
	FrontProxyCA pki.CertKey `json:"frontProxyCA"`
	// EtcdCA issues etcd's certificates and those of its clients.
	EtcdCA pki.CertKey `json:"etcdCA"`
	// KubeletServingCA issues the kubelets' serving certificates. Only the API server trusts it.
	KubeletServingCA pki.CertKey `json:"kubeletServingCA"`
	// ServiceAccountKey signs service account tokens (ES256), PEM PKCS#8.
	ServiceAccountKey string `json:"serviceAccountKey"`
	// EncryptionKey encrypts secrets in etcd. Each ciphertext includes its name, EncryptionKeyName.
	EncryptionKey     []byte `json:"encryptionKey"`
	EncryptionKeyName string `json:"encryptionKeyName"`
	// Accepted holds what the components trust in addition to the values above during a rotation.
	Accepted KubernetesAccepted `json:"accepted,omitzero"`
}

// String lists the CAs and never prints a key, so logging the secrets does not leak them.
func (k KubernetesSecrets) String() string {
	return fmt.Sprintf("k8ssecrets.KubernetesSecrets{ca: %v, frontProxyCA: %v, etcdCA: %v, kubeletServingCA: %v, serviceAccountKey: redacted, encryptionKey: redacted}",
		k.CA, k.FrontProxyCA, k.EtcdCA, k.KubeletServingCA)
}

// GoString redacts the secrets like String.
func (k KubernetesSecrets) GoString() string {
	return k.String()
}

// caSlot is one Kubernetes CA: the name of its material, and where the CA and the additionally
// accepted certificates are kept.
type caSlot struct {
	field    string
	ca       *pki.CertKey
	accepted *[]string
}

// caSlots lists the Kubernetes CAs in a fixed order.
func (k *KubernetesSecrets) caSlots() []caSlot {
	return []caSlot{
		{materialCA, &k.CA, &k.Accepted.CA},
		{materialFrontProxyCA, &k.FrontProxyCA, &k.Accepted.FrontProxyCA},
		{materialEtcdCA, &k.EtcdCA, &k.Accepted.EtcdCA},
		{materialKubeletServingCA, &k.KubeletServingCA, &k.Accepted.KubeletServingCA},
	}
}

// cas returns the Kubernetes CAs with their names, each starting with prefix.
func (k *KubernetesSecrets) cas(prefix string) []pki.NamedCA {
	var cas []pki.NamedCA
	for _, slot := range k.caSlots() {
		cas = append(cas, pki.NamedCA{Name: prefix + slot.field, CA: *slot.ca})
	}
	return cas
}

// Validate checks the sizes of the keys, and that every CA is a CA certificate with its key and
// that no two CAs share a key. Errors use the names of a Kubernetes share.
func (k *KubernetesSecrets) Validate() error {
	return k.validate("kubernetes.")
}

func (k *KubernetesSecrets) validate(prefix string) error {
	cas := k.cas(prefix)
	for _, ca := range cas {
		if ca.CA == (pki.CertKey{}) {
			return fmt.Errorf("%s is missing", ca.Name)
		}
		if err := pki.ValidateCA(ca.CA); err != nil {
			return fmt.Errorf("%s: %w", ca.Name, err)
		}
	}
	if err := pki.RequireDistinctCAs(cas...); err != nil {
		return err
	}
	if _, err := pki.ParseECKey(k.ServiceAccountKey); err != nil {
		return fmt.Errorf("%s%s: %w", prefix, materialServiceAccountKey, err)
	}
	if len(k.EncryptionKey) != EncryptionKeySize {
		return fmt.Errorf("%s%s must be %d bytes", prefix, materialEncryptionKey, EncryptionKeySize)
	}
	return nil
}

// Of returns the Kubernetes view of a cluster's materials.
func Of(s clustersecrets.Secrets) (KubernetesSecrets, error) {
	// Read each material as the nodes receive it: in the accept phase of a rotation, the next value
	// is already accepted.
	get := func(name string) (*clustersecrets.Material, error) {
		if m, ok := s.Materials[name]; !ok || m == nil {
			return nil, fmt.Errorf("cluster %s holds no Kubernetes materials; generate them with chalkctl secrets sync --cluster %s", s.Cluster, s.Cluster)
		} else if m.Type != kubernetesMaterials[name] {
			return nil, fmt.Errorf("materials.%s is %s; Kubernetes reads it as %s", name, m.Type, kubernetesMaterials[name])
		}
		m, err := s.Effective(name)
		return &m, err
	}
	var k KubernetesSecrets
	for _, slot := range k.caSlots() {
		m, err := get(slot.field)
		if err != nil {
			return KubernetesSecrets{}, err
		}
		*slot.ca = m.Current.CertKey()
		for _, a := range m.Accepted {
			*slot.accepted = append(*slot.accepted, a.Certificate)
		}
	}
	sa, err := get(materialServiceAccountKey)
	if err != nil {
		return KubernetesSecrets{}, err
	}
	k.ServiceAccountKey = sa.Current.Key
	for _, a := range sa.Accepted {
		k.Accepted.ServiceAccountKeys = append(k.Accepted.ServiceAccountKeys, a.PublicKey)
	}
	enc, err := get(materialEncryptionKey)
	if err != nil {
		return KubernetesSecrets{}, err
	}
	if k.EncryptionKey, err = base64.StdEncoding.DecodeString(enc.Current.Key); err != nil {
		return KubernetesSecrets{}, fmt.Errorf("materials.%s: %w", materialEncryptionKey, err)
	}
	k.EncryptionKeyName = enc.Current.Name
	for _, a := range enc.Accepted {
		key, err := base64.StdEncoding.DecodeString(a.Key)
		if err != nil {
			return KubernetesSecrets{}, fmt.Errorf("materials.%s: %w", materialEncryptionKey, err)
		}
		k.Accepted.EncryptionKeys = append(k.Accepted.EncryptionKeys, EncryptionKey{Name: a.Name, Key: key})
	}
	return k, nil
}

// KubernetesAccepted holds what the Kubernetes components trust in addition to the current values:
// CA certificates, service-account public keys (PEM), and encryption keys that decrypt but do not
// encrypt.
type KubernetesAccepted struct {
	CA                 []string        `json:"ca,omitempty"`
	FrontProxyCA       []string        `json:"frontProxyCA,omitempty"`
	EtcdCA             []string        `json:"etcdCA,omitempty"`
	KubeletServingCA   []string        `json:"kubeletServingCA,omitempty"`
	ServiceAccountKeys []string        `json:"serviceAccountKeys,omitempty"`
	EncryptionKeys     []EncryptionKey `json:"encryptionKeys,omitempty"`
}

// String prints how much is accepted, and never an encryption key.
func (a KubernetesAccepted) String() string {
	return fmt.Sprintf("k8ssecrets.KubernetesAccepted{ca: %d, frontProxyCA: %d, etcdCA: %d, kubeletServingCA: %d, serviceAccountKeys: %d, encryptionKeys: %v}",
		len(a.CA), len(a.FrontProxyCA), len(a.EtcdCA), len(a.KubeletServingCA), len(a.ServiceAccountKeys), a.EncryptionKeys)
}

// GoString redacts like String.
func (a KubernetesAccepted) GoString() string { return a.String() }

// EncryptionKey is a key the API server decrypts with. Name is the name in its ciphertexts.
type EncryptionKey struct {
	Name string `json:"name"`
	Key  []byte `json:"key"`
}

// String returns the key's name and never prints the key.
func (k EncryptionKey) String() string {
	return fmt.Sprintf("k8ssecrets.EncryptionKey{name: %s, redacted}", k.Name)
}

// GoString redacts like String.
func (k EncryptionKey) GoString() string { return k.String() }

// Fingerprint identifies the key without revealing it. It is a hash of the key that cannot be
// mistaken for a certificate's hash.
func (k EncryptionKey) Fingerprint() string {
	sum := sha256.Sum256(append([]byte("chalkos encryption key\x00"), k.Key...))
	return hex.EncodeToString(sum[:])
}

// ValidateAccepted checks what the Kubernetes components accept in addition to the current values.
// Certificates must be those of CAs, public keys must be P-256, and encryption keys must have the
// right size and unique names that the API server can tell apart. Without a service-account key and
// an encryption key, as in a worker's share, only CA certificates are allowed.
func (k KubernetesSecrets) ValidateAccepted() error {
	return k.validateAccepted("kubernetes.")
}

func (k KubernetesSecrets) validateAccepted(prefix string) error {
	for _, slot := range k.caSlots() {
		for i, c := range *slot.accepted {
			if err := pki.ValidateRoot(c); err != nil {
				return fmt.Errorf("%s%s.accepted[%d]: %w", prefix, slot.field, i, err)
			}
		}
	}
	if k.ServiceAccountKey == "" && len(k.EncryptionKey) == 0 {
		if len(k.Accepted.ServiceAccountKeys) > 0 || len(k.Accepted.EncryptionKeys) > 0 {
			return fmt.Errorf("%saccepted holds keys without the keys they are accepted besides", prefix)
		}
		return nil
	}
	signing, err := pki.ServiceAccountPublicKey(k.ServiceAccountKey)
	if err != nil {
		return fmt.Errorf("%s%s: %w", prefix, materialServiceAccountKey, err)
	}
	seen := map[string]bool{}
	for i, pub := range append([]string{signing}, k.Accepted.ServiceAccountKeys...) {
		fp, err := pki.PublicKeyFingerprint(pub)
		if err != nil {
			return fmt.Errorf("%s%s.accepted[%d]: %w", prefix, materialServiceAccountKey, i-1, err)
		}
		if seen[fp] {
			return fmt.Errorf("%s%s.accepted repeats a key", prefix, materialServiceAccountKey)
		}
		seen[fp] = true
	}
	names := map[string]bool{}
	for i, key := range k.EncryptionKeys() {
		if err := validKeyName(key.Name); err != nil {
			return fmt.Errorf("the encryption key %d: %w", i, err)
		}
		if names[key.Name] {
			return fmt.Errorf("two encryption keys are named %s; the API server tells them apart by name", key.Name)
		}
		names[key.Name] = true
		if len(key.Key) != EncryptionKeySize {
			return fmt.Errorf("the encryption key %s must be %d bytes", key.Name, EncryptionKeySize)
		}
	}
	return nil
}

// validKeyName checks the name of an encryption key. The API server writes it before ciphertexts,
// as k8s:enc:secretbox:v1:<name>:, and chalkctl prints it, so it must have no colon, space or
// control character.
func validKeyName(name string) error {
	if name == "" || strings.ContainsFunc(name, func(r rune) bool { return r == ':' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("the name %q is empty or holds a colon, space or control character", name)
	}
	return nil
}

// EncryptionKeys returns the keys the API server decrypts with. The first one also encrypts.
func (k KubernetesSecrets) EncryptionKeys() []EncryptionKey {
	return append([]EncryptionKey{{Name: k.EncryptionKeyName, Key: k.EncryptionKey}}, k.Accepted.EncryptionKeys...)
}

// ServiceAccountPublicKeys returns the public keys whose tokens the API server accepts, starting
// with that of the signing key.
func (k KubernetesSecrets) ServiceAccountPublicKeys() ([]string, error) {
	pub, err := pki.ServiceAccountPublicKey(k.ServiceAccountKey)
	if err != nil {
		return nil, err
	}
	return append([]string{pub}, k.Accepted.ServiceAccountKeys...), nil
}

// CABundle returns the trusted Kubernetes CAs, starting with the issuing one. FrontProxyCABundle,
// EtcdCABundle and KubeletServingCABundle do the same for the front-proxy, etcd and kubelet serving
// CAs.
func (k KubernetesSecrets) CABundle() string {
	return trustBundle(k.CA, k.Accepted.CA)
}

func (k KubernetesSecrets) FrontProxyCABundle() string {
	return trustBundle(k.FrontProxyCA, k.Accepted.FrontProxyCA)
}

func (k KubernetesSecrets) EtcdCABundle() string {
	return trustBundle(k.EtcdCA, k.Accepted.EtcdCA)
}

func (k KubernetesSecrets) KubeletServingCABundle() string {
	return trustBundle(k.KubeletServingCA, k.Accepted.KubeletServingCA)
}

// trustBundle returns the bundle of the issuing CA, followed by the additionally accepted
// certificates.
func trustBundle(ca pki.CertKey, accepted []string) string {
	return pki.Bundle(append([]string{ca.Certificate}, accepted...)...)
}
