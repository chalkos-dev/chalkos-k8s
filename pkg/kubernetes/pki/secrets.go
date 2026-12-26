// The comments // --8<-- mark the section the docs include.

// Package pki issues the certificates of a chalkos Kubernetes cluster from the materials on its
// nodes: the control plane's certificates and kubeconfigs, and the kubelets' client certificates.
package pki

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"io/fs"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// Groups and name prefixes that have a meaning in Kubernetes. ClusterAdminGroup is the group that
// the add-ons bind to cluster-admin. The operation kubeconfig issues its certificates for the same
// group, see modules/k8s/operations.nix.
const (
	NodesGroup        = "system:nodes"
	NodeUserPrefix    = "system:node:"
	ClusterAdminGroup = "chalkos:cluster-admins"
)

// The Kubernetes images' materials, as declared in modules/k8s/secrets.nix.
const (
	MaterialCA                = "ca"
	MaterialFrontProxyCA      = "frontProxyCA"
	MaterialEtcdCA            = "etcdCA"
	MaterialKubeletServingCA  = "kubeletServingCA"
	MaterialServiceAccountKey = "serviceAccountKey"
	MaterialEncryptionKey     = "encryptionKey"
	MaterialKubeletClient     = "kubeletClient"
)

// Secrets are the Kubernetes materials on a node, as given by its role's shares. A control plane
// has every CA with its key, the other keys and the node issuer. A worker has the certificates of
// the Kubernetes and kubelet serving CAs, and a kubelet client certificate.
type Secrets struct {
	// CA is the Kubernetes CA. Workers have only the certificate, control-plane nodes also the key.
	CA pki.CertKey
	// CACross is the new Kubernetes CA, cross-signed by the old one, in PEM. It is set only while a
	// rotation of the Kubernetes CAs runs.
	CACross string
	// KubeletServingCA is the kubelet serving CA. Control-plane nodes also have its key. Workers
	// have only the certificate, and show it in their status as the issuer of their kubelet's
	// serving certificate.
	KubeletServingCA *pki.CertKey
	// The rest of the control plane's secrets.
	FrontProxyCA      *pki.CertKey
	EtcdCA            *pki.CertKey
	ServiceAccountKey string
	EncryptionKey     []byte
	// Kubelet is a worker's kubelet client certificate. The kubelet renews it itself.
	Kubelet *pki.CertKey
	// EncryptionKeyName is the name of the encryption key in ciphertexts.
	EncryptionKeyName string
	// Accepted holds what the node trusts in addition to the values above during a rotation. On a
	// worker these are only Kubernetes and kubelet serving CAs.
	Accepted *k8ssecrets.KubernetesAccepted
}

// ReadSecrets reads the node's Kubernetes materials with read, and validates them for the node's
// kind, which it derives from their keys. For a material that the node does not have, read must
// return an error that wraps fs.ErrNotExist.
func ReadSecrets(read func(name string) (materials.Files, error)) (Secrets, error) {
	var s Secrets
	var a k8ssecrets.KubernetesAccepted
	get := func(name string, need bool) (materials.Files, bool, error) {
		f, err := read(name)
		switch {
		case errors.Is(err, fs.ErrNotExist) && !need:
			return f, false, nil
		case err != nil:
			return f, false, fmt.Errorf("Kubernetes materials: %w", err)
		}
		return f, true, nil
	}
	ca := func(name string, need bool, accepted *[]string) (*pki.CertKey, error) {
		f, ok, err := get(name, need)
		if !ok {
			return nil, err
		}
		if name == MaterialCA {
			s.CACross = string(f.Cross)
		}
		if accepted != nil {
			if *accepted, err = splitPEM(name, f.Accepted); err != nil {
				return nil, err
			}
		}
		return &pki.CertKey{Certificate: string(f.Cert), Key: string(f.Key)}, nil
	}
	main, err := ca(MaterialCA, true, &a.CA)
	if err != nil {
		return Secrets{}, err
	}
	s.CA = *main
	if s.KubeletServingCA, err = ca(MaterialKubeletServingCA, true, &a.KubeletServingCA); err != nil {
		return Secrets{}, err
	}
	if s.FrontProxyCA, err = ca(MaterialFrontProxyCA, false, &a.FrontProxyCA); err != nil {
		return Secrets{}, err
	}
	if s.EtcdCA, err = ca(MaterialEtcdCA, false, &a.EtcdCA); err != nil {
		return Secrets{}, err
	}
	if s.Kubelet, err = ca(MaterialKubeletClient, false, nil); err != nil {
		return Secrets{}, err
	}
	sa, ok, err := get(MaterialServiceAccountKey, false)
	if err != nil {
		return Secrets{}, err
	}
	if ok {
		s.ServiceAccountKey = string(sa.Key)
		if a.ServiceAccountKeys, err = splitPEM(MaterialServiceAccountKey, sa.Accepted); err != nil {
			return Secrets{}, err
		}
	}
	enc, ok, err := get(MaterialEncryptionKey, false)
	if err != nil {
		return Secrets{}, err
	}
	if ok {
		s.EncryptionKey, s.EncryptionKeyName = enc.KeyBytes, enc.Name
		keys, err := enc.AcceptedKeys()
		if err != nil {
			return Secrets{}, fmt.Errorf("Kubernetes materials: %s: %w", MaterialEncryptionKey, err)
		}
		for _, k := range keys {
			a.EncryptionKeys = append(a.EncryptionKeys, k8ssecrets.EncryptionKey{Name: k.Name, Key: k.Key})
		}
	}
	if !isZero(a) {
		s.Accepted = &a
	}
	return s, nil
}

// splitPEM splits PEM data into its blocks and encodes each on its own.
func splitPEM(name string, data []byte) ([]string, error) {
	var out []string
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			if len(strings.TrimSpace(string(rest))) > 0 {
				return nil, fmt.Errorf("Kubernetes materials: %s: the accepted values hold data that is no PEM", name)
			}
			return out, nil
		}
		out = append(out, string(pem.EncodeToMemory(block)))
	}
}

// Kind returns the kind of node the materials are for. Only a control plane's include the key of
// the Kubernetes CA.
func (s Secrets) Kind() string {
	if s.CA.Key != "" {
		return kubernetes.KindControlPlane
	}
	return kubernetes.KindWorker
}

func isZero(a k8ssecrets.KubernetesAccepted) bool {
	return len(a.CA)+len(a.FrontProxyCA)+len(a.EtcdCA)+len(a.KubeletServingCA)+len(a.ServiceAccountKeys)+len(a.EncryptionKeys) == 0
}

// secrets converts the materials to KubernetesSecrets. CAs and keys that the node does not have
// stay empty.
func (s Secrets) secrets() k8ssecrets.KubernetesSecrets {
	k := k8ssecrets.KubernetesSecrets{CA: s.CA, ServiceAccountKey: s.ServiceAccountKey, EncryptionKey: s.EncryptionKey, EncryptionKeyName: s.EncryptionKeyName}
	if s.FrontProxyCA != nil {
		k.FrontProxyCA = *s.FrontProxyCA
	}
	if s.EtcdCA != nil {
		k.EtcdCA = *s.EtcdCA
	}
	if s.KubeletServingCA != nil {
		k.KubeletServingCA = *s.KubeletServingCA
	}
	if s.Accepted != nil {
		k.Accepted = *s.Accepted
	}
	return k
}

// --8<-- [start:cross]

// servingCross returns the cross certificate that the API server sends after its own, or "" if
// there is none. It is CACross from the rotation's switch to its finish, while the CA it certifies
// issues. A client that trusts only the old Kubernetes CA can then verify the API server.
func (s Secrets) servingCross() (string, error) {
	if s.CACross == "" {
		return "", nil
	}
	cross, err := pki.ParseOneCertificate(s.CACross)
	if err != nil {
		return "", fmt.Errorf("the Kubernetes CA's cross certificate: %w", err)
	}
	ca, _, err := s.CA.Parse()
	if err != nil {
		return "", err
	}
	if !bytes.Equal(cross.RawSubjectPublicKeyInfo, ca.RawSubjectPublicKeyInfo) {
		return "", nil
	}
	return s.CACross, nil
}

// --8<-- [end:cross]

// CABundle returns the Kubernetes CAs the node trusts, starting with the issuing one.
// FrontProxyCABundle, EtcdCABundle and KubeletServingCABundle do the same for the front-proxy, etcd
// and kubelet serving CAs of a control plane.
func (s Secrets) CABundle() string { return s.secrets().CABundle() }

func (s Secrets) FrontProxyCABundle() string { return s.secrets().FrontProxyCABundle() }

func (s Secrets) EtcdCABundle() string { return s.secrets().EtcdCABundle() }

func (s Secrets) KubeletServingCABundle() string { return s.secrets().KubeletServingCABundle() }

// ServiceAccountPublicKeys returns the public keys whose tokens the API server accepts, starting
// with that of the signing key.
func (s Secrets) ServiceAccountPublicKeys() ([]string, error) {
	return s.secrets().ServiceAccountPublicKeys()
}

// EncryptionKeys returns the keys the API server decrypts with. The first one also encrypts.
func (s Secrets) EncryptionKeys() []k8ssecrets.EncryptionKey {
	return s.secrets().EncryptionKeys()
}

// IssueKubeletClient issues the client certificate with which a node's kubelet authenticates.
func IssueKubeletClient(ca pki.CertKey, node string, now time.Time) (pki.CertKey, error) {
	if node == "" {
		return pki.CertKey{}, errors.New("no node name")
	}
	return pki.IssueLeaf(ca, pki.Leaf{CommonName: NodeUserPrefix + node, Organization: []string{NodesGroup}, Client: true}, now)
}

// Validate checks that the materials have what a node of the kind needs and nothing that a worker
// must not have. A worker's kubelet certificate must be for node, so that a node never runs its
// kubelet as another node.
func (s Secrets) Validate(kind, node string) error {
	switch kind {
	case kubernetes.KindControlPlane:
		if s.FrontProxyCA == nil || s.EtcdCA == nil || s.KubeletServingCA == nil || s.Kubelet != nil {
			return errors.New("a control plane holds the front-proxy, etcd and kubelet serving CAs and no kubelet certificate")
		}
		k := s.secrets()
		if err := k.Validate(); err != nil {
			return fmt.Errorf("Kubernetes materials: %w", err)
		}
		if err := s.validateAccepted(); err != nil {
			return err
		}
	case kubernetes.KindWorker:
		if s.CA.Key != "" || s.FrontProxyCA != nil || s.EtcdCA != nil || s.ServiceAccountKey != "" || s.EncryptionKey != nil || s.EncryptionKeyName != "" {
			return errors.New("a worker holds no CA key, service account key or encryption key")
		}
		if a := s.Accepted; a != nil && (len(a.FrontProxyCA)+len(a.EtcdCA)+len(a.ServiceAccountKeys)+len(a.EncryptionKeys) > 0) {
			return errors.New("a worker accepts the Kubernetes and kubelet serving CAs alone")
		}
		if err := s.validateAccepted(); err != nil {
			return err
		}
		ca, err := pki.ParseOneCertificate(s.CA.Certificate)
		if err != nil {
			return fmt.Errorf("Kubernetes materials: ca: %w", err)
		}
		if s.KubeletServingCA == nil || s.KubeletServingCA.Key != "" {
			return errors.New("a worker holds the kubelet serving CA's certificate without its key")
		}
		if err := pki.ValidateRoot(s.KubeletServingCA.Certificate); err != nil {
			return fmt.Errorf("Kubernetes materials: kubeletServingCA: %w", err)
		}
		if s.Kubelet == nil {
			return errors.New("a worker holds a kubelet client certificate")
		}
		cert, _, err := s.Kubelet.Parse()
		if err != nil {
			return fmt.Errorf("Kubernetes materials: kubelet: %w", err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(ca)
		name, err := VerifyKubeletClient(cert, roots, cert.NotBefore)
		if err != nil {
			return fmt.Errorf("Kubernetes materials: %w", err)
		}
		if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
			return fmt.Errorf("Kubernetes materials: the kubelet certificate's node name %q is invalid: %s", name, strings.Join(errs, "; "))
		}
		if node != "" && name != node {
			return fmt.Errorf("Kubernetes materials: the kubelet certificate is for node %q, not %q", name, node)
		}
	default:
		return fmt.Errorf("Kubernetes materials: unknown kind %q", kind)
	}
	return nil
}

// VerifyKubeletClient checks that cert is a kubelet client certificate issued by roots and valid at
// the time at. It returns the node the certificate is for.
func VerifyKubeletClient(cert *x509.Certificate, roots *x509.CertPool, at time.Time) (string, error) {
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, CurrentTime: at}); err != nil {
		return "", fmt.Errorf("the kubelet certificate does not verify against the CA: %w", err)
	}
	// Any other group would give the kubelet more rights than the node authorizer allows a node.
	// The worst case is system:masters.
	if !slices.Equal(cert.Subject.Organization, []string{NodesGroup}) {
		return "", fmt.Errorf("the kubelet certificate's groups are %q, want only %q", cert.Subject.Organization, NodesGroup)
	}
	name, ok := strings.CutPrefix(cert.Subject.CommonName, NodeUserPrefix)
	if !ok || name == "" {
		return "", fmt.Errorf("the kubelet certificate is for %q, not a node", cert.Subject.CommonName)
	}
	return name, nil
}

// validateAccepted checks what the materials accept in addition to the current values, and the name
// of the encrypting key even if nothing else is accepted. No accepted CA may share a key with an
// issuing one or with the node issuer.
func (s Secrets) validateAccepted() error {
	k := s.secrets()
	if err := k.ValidateAccepted(); err != nil {
		return fmt.Errorf("Kubernetes materials: %w", err)
	}
	cas := []pki.NamedCA{{Name: "ca", CA: s.CA}}
	if s.FrontProxyCA != nil {
		cas = append(cas, pki.NamedCA{Name: "frontProxyCA", CA: *s.FrontProxyCA}, pki.NamedCA{Name: "etcdCA", CA: *s.EtcdCA})
	}
	if s.KubeletServingCA != nil {
		cas = append(cas, pki.NamedCA{Name: "kubeletServingCA", CA: *s.KubeletServingCA})
	}
	for _, list := range []struct {
		name  string
		certs []string
	}{{"accepted.ca", k.Accepted.CA}, {"accepted.frontProxyCA", k.Accepted.FrontProxyCA}, {"accepted.etcdCA", k.Accepted.EtcdCA}, {"accepted.kubeletServingCA", k.Accepted.KubeletServingCA}} {
		for i, c := range list.certs {
			cas = append(cas, pki.NamedCA{Name: fmt.Sprintf("%s[%d]", list.name, i), CA: pki.CertKey{Certificate: c}})
		}
	}
	if err := pki.RequireDistinctCAs(cas...); err != nil {
		return fmt.Errorf("Kubernetes materials: %w", err)
	}
	return nil
}

// Node returns the name of the node that a worker's kubelet certificate is for. It is empty on a
// control plane.
func (s Secrets) Node() string {
	if s.Kubelet == nil {
		return ""
	}
	cert, err := pki.ParseCertificate([]byte(s.Kubelet.Certificate))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(cert.Subject.CommonName, NodeUserPrefix)
}

// String redacts the materials, so that logging them, or an error that wraps them, never leaks a
// key.
func (s Secrets) String() string {
	return fmt.Sprintf("kubernetes.Secrets{kind: %s, redacted}", s.Kind())
}

// GoString redacts the materials like String.
func (s Secrets) GoString() string {
	return s.String()
}
