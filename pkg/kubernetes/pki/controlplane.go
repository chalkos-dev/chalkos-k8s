// The comments // --8<-- mark the section the docs include.

package pki

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// Names in the control plane's certificates.
const (
	APIServerKubeletClientUser = "chalkos:kube-apiserver-kubelet-client"
	APIServerEtcdClientUser    = "chalkos:kube-apiserver-etcd-client"
	FrontProxyClientUser       = "front-proxy-client"
	ControllerManagerUser      = "system:kube-controller-manager"
	SchedulerUser              = "system:kube-scheduler"
	// ChalkdUser is chalkd's own identity on the control plane. Its certificate exists only in
	// memory. It is in system:masters, because it creates the RBAC bindings that everything else
	// depends on.
	ChalkdUser   = "chalkos:chalkd"
	MastersGroup = "system:masters"
)

// Files of the control plane's certificates, keys and kubeconfigs, relative to the directory that
// the static pods mount.
//
// The CA files ca.crt, front-proxy-ca.crt, kubelet-serving-ca.crt and etcd/ca.crt have every CA the
// components trust, starting with the issuing one. The controller-manager signs with ca-signing.crt
// and kubelet-serving-ca-signing.crt, which have only the issuing Kubernetes and kubelet serving
// CAs. sa.pub has every service-account public key the API server accepts.
const (
	FileCA                      = "ca.crt"
	FileCASigning               = "ca-signing.crt"
	FileCAKey                   = "ca.key"
	FileFrontProxyCA            = "front-proxy-ca.crt"
	FileFrontProxyClient        = "front-proxy-client.crt"
	FileFrontProxyClientKey     = "front-proxy-client.key"
	FileKubeletServingCA        = "kubelet-serving-ca.crt"
	FileKubeletServingCASigning = "kubelet-serving-ca-signing.crt"
	FileKubeletServingCAKey     = "kubelet-serving-ca.key"
	FileAPIServer               = "apiserver.crt"
	FileAPIServerKey            = "apiserver.key"
	FileAPIServerKubeletClient  = "apiserver-kubelet-client.crt"
	FileAPIServerKubeletKey     = "apiserver-kubelet-client.key"
	FileAPIServerEtcdClient     = "apiserver-etcd-client.crt"
	FileAPIServerEtcdClientKey  = "apiserver-etcd-client.key"
	FileServiceAccountKey       = "sa.key"
	FileServiceAccountPub       = "sa.pub"
	FileEncryptionConfig        = "encryption.json"
	FileAuthenticationConfig    = "authentication.json"
	FileControllerManagerConfig = "controller-manager.kubeconfig"
	FileSchedulerConfig         = "scheduler.kubeconfig"
	FileEtcdCA                  = "etcd/ca.crt"
	FileEtcdServer              = "etcd/server.crt"
	FileEtcdServerKey           = "etcd/server.key"
	FileEtcdPeer                = "etcd/peer.crt"
	FileEtcdPeerKey             = "etcd/peer.key"
)

// ControlPlane issues the certificates and kubeconfigs of a control-plane node's static pods from
// its materials. They are valid for one year. They are issued again at every boot, when they are due
// for renewal, and when CheckControlPlane finds that they no longer fit.
func ControlPlane(s Secrets, c kubernetes.Cluster, n kubernetes.Node, now time.Time) (map[string][]byte, error) {
	return controlPlaneFiles(s, c, n, func(file string, ca pki.CertKey, l pki.Leaf) (pki.CertKey, error) {
		ck, err := pki.IssueLeaf(ca, l, now)
		if err != nil {
			return pki.CertKey{}, fmt.Errorf("issue %s: %w", file, err)
		}
		return ck, nil
	})
}

// CheckControlPlane checks that files, which ControlPlane issued earlier, still fit. They do if
// ControlPlane would return the same ones now, apart from new leaf keys and later expiries. The
// error says what differs and never contains a key.
//
// Each leaf certificate must be valid at now, name exactly what it would name now, and come from the
// CA that issues now. A CA that is only accepted during a rotation is not enough, because the
// finish removes it.
func CheckControlPlane(files map[string][]byte, s Secrets, c kubernetes.Cluster, n kubernetes.Node, now time.Time) error {
	want, err := controlPlaneFiles(s, c, n, func(file string, ca pki.CertKey, l pki.Leaf) (pki.CertKey, error) {
		ck, err := leafIn(files, file)
		if err == nil {
			err = checkLeaf(ck, ca, l, now)
		}
		if err != nil {
			return pki.CertKey{}, fmt.Errorf("%s: %w", file, err)
		}
		return ck, nil
	})
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if !bytes.Equal(files[name], want[name]) {
			return fmt.Errorf("%s changed", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("%s is not one of the control plane's files", name)
		}
	}
	return nil
}

// checkLeaf checks that ca would issue ck for l at now, apart from the key and the expiry.
func checkLeaf(ck, ca pki.CertKey, l pki.Leaf, now time.Time) error {
	cert, _, err := ck.Parse()
	if err != nil {
		return err
	}
	issuer, err := pki.BundlePool(ca.Certificate)
	if err != nil {
		return fmt.Errorf("the issuing CA: %w", err)
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: issuer, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return fmt.Errorf("it does not verify against the issuing CA: %w", err)
	}
	if !pki.NamesOf(cert).Equal(pki.NodeNames{CommonName: l.CommonName, DNSNames: l.DNSNames, IPs: l.IPs}) {
		return errors.New("the names it is issued for changed")
	}
	var usages []x509.ExtKeyUsage
	if l.Server {
		usages = append(usages, x509.ExtKeyUsageServerAuth)
	}
	if l.Client {
		usages = append(usages, x509.ExtKeyUsageClientAuth)
	}
	if !slices.Equal(cert.ExtKeyUsage, usages) || !slices.Equal(cert.Subject.Organization, l.Organization) {
		return errors.New("its usages or groups changed")
	}
	return nil
}

// leafSource returns the certificate and key for file, one of Leaves or Kubeconfigs. ca is the CA
// that issues it, and l what it is issued for.
type leafSource func(file string, ca pki.CertKey, l pki.Leaf) (pki.CertKey, error)

// controlPlaneFiles returns the files of a control-plane node's static pods, with the leaf
// certificates from leaf. ControlPlane and CheckControlPlane share it, so the check covers every
// file.
func controlPlaneFiles(s Secrets, c kubernetes.Cluster, n kubernetes.Node, leaf leafSource) (map[string][]byte, error) {
	if s.Kind() != kubernetes.KindControlPlane {
		return nil, errors.New("the node's materials are not a control plane's")
	}
	loopback := []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1}), netip.IPv6Loopback()}
	nodeIPs := n.CertificateIPs()

	apiServerIPs := append(append([]netip.Addr{c.APIServerServiceIP()}, loopback...), nodeIPs...)
	apiServerNames := []string{"localhost", "kubernetes", "kubernetes.default", "kubernetes.default.svc", "kubernetes.default.svc." + c.Domain, n.Name}
	// Include the endpoint's DNS name, if it has one, and its addresses, so that clients that
	// connect by address can verify the certificate too. Include every VIP, because clients may use
	// any of them and not only the endpoint's.
	if name := c.EndpointName(); name != "" {
		apiServerNames = append(apiServerNames, name)
	}
	for _, ip := range append(c.EndpointAddressList(), c.VIPAddresses()...) {
		if !slices.Contains(apiServerIPs, ip) {
			apiServerIPs = append(apiServerIPs, ip)
		}
	}
	etcdIPs := append(slices.Clone(loopback), nodeIPs...)
	etcdNames := []string{"localhost", n.Name}

	files := map[string][]byte{
		FileCA:                      []byte(s.CABundle()),
		FileCASigning:               []byte(s.CA.Certificate),
		FileCAKey:                   []byte(s.CA.Key),
		FileFrontProxyCA:            []byte(s.FrontProxyCABundle()),
		FileEtcdCA:                  []byte(s.EtcdCABundle()),
		FileKubeletServingCA:        []byte(s.KubeletServingCABundle()),
		FileKubeletServingCASigning: []byte(s.KubeletServingCA.Certificate),
		FileKubeletServingCAKey:     []byte(s.KubeletServingCA.Key),
	}
	// --8<-- [start:leaves]
	leaves := []struct {
		cert, key string
		ca        pki.CertKey
		leaf      pki.Leaf
	}{
		{FileAPIServer, FileAPIServerKey, s.CA, pki.Leaf{CommonName: "kube-apiserver", DNSNames: apiServerNames, IPs: certificateIPs(apiServerIPs), Server: true}},
		{FileAPIServerKubeletClient, FileAPIServerKubeletKey, s.CA, pki.Leaf{CommonName: APIServerKubeletClientUser, Client: true}},
		{FileAPIServerEtcdClient, FileAPIServerEtcdClientKey, *s.EtcdCA, pki.Leaf{CommonName: APIServerEtcdClientUser, Client: true}},
		{FileFrontProxyClient, FileFrontProxyClientKey, *s.FrontProxyCA, pki.Leaf{CommonName: FrontProxyClientUser, Client: true}},
		{FileEtcdServer, FileEtcdServerKey, *s.EtcdCA, pki.Leaf{CommonName: n.Name, DNSNames: etcdNames, IPs: certificateIPs(etcdIPs), Server: true, Client: true}},
		{FileEtcdPeer, FileEtcdPeerKey, *s.EtcdCA, pki.Leaf{CommonName: n.Name, DNSNames: etcdNames, IPs: certificateIPs(etcdIPs), Server: true, Client: true}},
	}
	// --8<-- [end:leaves]
	for _, l := range leaves {
		ck, err := leaf(l.cert, l.ca, l.leaf)
		if err != nil {
			return nil, err
		}
		files[l.cert] = []byte(ck.Certificate)
		files[l.key] = []byte(ck.Key)
	}
	cross, err := s.servingCross()
	if err != nil {
		return nil, err
	}
	files[FileAPIServer] = append(files[FileAPIServer], cross...)

	for _, kc := range []struct{ file, user string }{
		{FileControllerManagerConfig, ControllerManagerUser},
		{FileSchedulerConfig, SchedulerUser},
	} {
		ck, err := leaf(kc.file, s.CA, pki.Leaf{CommonName: kc.user, Client: true})
		if err != nil {
			return nil, err
		}
		data, err := Kubeconfig{Name: "chalkos", Server: c.LocalAPIServer(), CA: []byte(s.CABundle()), Client: ck}.Encode()
		if err != nil {
			return nil, err
		}
		files[kc.file] = data
	}

	pubs, err := s.ServiceAccountPublicKeys()
	if err != nil {
		return nil, fmt.Errorf("service account key: %w", err)
	}
	files[FileServiceAccountKey] = []byte(s.ServiceAccountKey)
	files[FileServiceAccountPub] = []byte(strings.Join(pubs, ""))

	encryption, err := encryptionConfig(s.EncryptionKeys())
	if err != nil {
		return nil, err
	}
	files[FileEncryptionConfig] = encryption
	files[FileAuthenticationConfig], err = authenticationConfig()
	if err != nil {
		return nil, err
	}
	return files, nil
}

// certificateIPs converts addresses to a certificate's IP addresses.
func certificateIPs(addrs []netip.Addr) []net.IP {
	ips := make([]net.IP, len(addrs))
	for i, a := range addrs {
		ips[i] = net.IP(a.AsSlice())
	}
	return ips
}

// authenticationConfiguration is the API server's authentication configuration file, with its
// fields in key order.
type authenticationConfiguration struct {
	Anonymous struct {
		Conditions []anonymousCondition `json:"conditions"`
		Enabled    bool                 `json:"enabled"`
	} `json:"anonymous"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
}

type anonymousCondition struct {
	Path string `json:"path"`
}

// authenticationConfig allows anonymous requests only to the health endpoints, because the kubelet
// probes them without credentials.
func authenticationConfig() ([]byte, error) {
	config := authenticationConfiguration{APIVersion: "apiserver.config.k8s.io/v1", Kind: "AuthenticationConfiguration"}
	config.Anonymous.Enabled = true
	for _, path := range []string{"/livez", "/readyz", "/healthz"} {
		config.Anonymous.Conditions = append(config.Anonymous.Conditions, anonymousCondition{Path: path})
	}
	return json.MarshalIndent(config, "", "  ")
}

// EncryptedResources are the resources the API server encrypts in etcd.
var EncryptedResources = []string{"secrets"}

// The API server's encryption configuration file, with its fields in key order.
type (
	encryptionConfiguration struct {
		APIVersion string                `json:"apiVersion"`
		Kind       string                `json:"kind"`
		Resources  []encryptionResources `json:"resources"`
	}
	encryptionResources struct {
		Providers []encryptionProvider `json:"providers"`
		Resources []string             `json:"resources"`
	}
	// encryptionProvider holds one provider.
	encryptionProvider struct {
		Identity  *struct{}  `json:"identity,omitempty"`
		Secretbox *secretbox `json:"secretbox,omitempty"`
	}
	secretbox struct {
		Keys []secretboxKey `json:"keys"`
	}
	secretboxKey struct {
		Name   string `json:"name"`
		Secret []byte `json:"secret"`
	}
)

// encryptionConfig encrypts secrets with secretbox and the first of the keys. The other keys only
// decrypt what was encrypted with them. The provider identity reads secrets that were written
// before encryption was configured.
func encryptionConfig(keys []k8ssecrets.EncryptionKey) ([]byte, error) {
	var box secretbox
	for _, key := range keys {
		if len(key.Key) != k8ssecrets.EncryptionKeySize {
			return nil, fmt.Errorf("the encryption key %s must be %d bytes", key.Name, k8ssecrets.EncryptionKeySize)
		}
		box.Keys = append(box.Keys, secretboxKey{Name: key.Name, Secret: key.Key})
	}
	return json.MarshalIndent(encryptionConfiguration{
		APIVersion: "apiserver.config.k8s.io/v1",
		Kind:       "EncryptionConfiguration",
		Resources: []encryptionResources{{
			Resources: EncryptedResources,
			Providers: []encryptionProvider{{Secretbox: &box}, {Identity: &struct{}{}}},
		}},
	}, "", "  ")
}

// ParseEncryptionConfig returns the secretbox keys of a configuration written by encryptionConfig,
// starting with the encrypting one.
func ParseEncryptionConfig(data []byte) ([]k8ssecrets.EncryptionKey, error) {
	var config encryptionConfiguration
	if err := json.Unmarshal(data, &config); err != nil {
		// Do not quote the configuration, because it contains keys.
		return nil, errors.New("the encryption configuration is no JSON")
	}
	for _, r := range config.Resources {
		for _, p := range r.Providers {
			if p.Secretbox == nil {
				continue
			}
			var keys []k8ssecrets.EncryptionKey
			for _, k := range p.Secretbox.Keys {
				keys = append(keys, k8ssecrets.EncryptionKey{Name: k.Name, Key: k.Secret})
			}
			return keys, nil
		}
	}
	return nil, errors.New("the encryption configuration has no secretbox keys")
}

// IssueChalkd issues chalkd's client certificate on a control-plane node, with a lifetime of
// validity.
func IssueChalkd(s Secrets, validity time.Duration, now time.Time) (pki.CertKey, error) {
	if s.Kind() != kubernetes.KindControlPlane {
		return pki.CertKey{}, errors.New("only control-plane nodes hold the CA key")
	}
	if validity <= 0 {
		return pki.CertKey{}, errors.New("chalkd's certificate needs a validity")
	}
	return pki.IssueLeaf(s.CA, pki.Leaf{CommonName: ChalkdUser, Organization: []string{MastersGroup}, Client: true, Validity: validity}, now)
}

// IssueEtcdClient issues chalkd's client certificate for etcd from the node's etcd CA, with a
// lifetime of validity. etcd accepts any client certificate of its CA.
func IssueEtcdClient(s Secrets, validity time.Duration, now time.Time) (pki.CertKey, error) {
	if s.Kind() != kubernetes.KindControlPlane || s.EtcdCA == nil {
		return pki.CertKey{}, errors.New("only control-plane nodes hold the etcd CA key")
	}
	if validity <= 0 {
		return pki.CertKey{}, errors.New("chalkd's certificate needs a validity")
	}
	return pki.IssueLeaf(*s.EtcdCA, pki.Leaf{CommonName: ChalkdUser, Client: true, Validity: validity}, now)
}

// Leaves are the files of the control plane's leaf certificates, which are renewed together.
// Kubeconfigs are the files of the kubeconfigs that embed one.
var (
	Leaves      = []string{FileAPIServer, FileAPIServerKubeletClient, FileAPIServerEtcdClient, FileFrontProxyClient, FileEtcdServer, FileEtcdPeer}
	Kubeconfigs = []string{FileControllerManagerConfig, FileSchedulerConfig}
)

// ControlPlaneLeaves parses the leaf certificates in the files that ControlPlane issued, and
// returns them by file name.
func ControlPlaneLeaves(files map[string][]byte) (map[string]*x509.Certificate, error) {
	leaves := map[string]*x509.Certificate{}
	for _, name := range slices.Concat(Leaves, Kubeconfigs) {
		ck, err := leafIn(files, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if leaves[name], err = pki.ParseCertificate([]byte(ck.Certificate)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return leaves, nil
}

// leafIn returns the leaf certificate in the file name, one of Leaves or Kubeconfigs, with its key.
// It leaves out the cross certificate that may follow the API server's own.
func leafIn(files map[string][]byte, name string) (pki.CertKey, error) {
	if slices.Contains(Kubeconfigs, name) {
		return kubeconfigClient(files[name])
	}
	cert, err := pki.ParseCertificate(files[name])
	if err != nil {
		return pki.CertKey{}, err
	}
	key := files[strings.TrimSuffix(name, ".crt")+".key"]
	return pki.CertKey{Certificate: pki.EncodeCertificate(cert.Raw), Key: string(key)}, nil
}

// kubeconfigClient returns the client certificate and key that a kubeconfig embeds.
func kubeconfigClient(data []byte) (pki.CertKey, error) {
	var kc kubeconfigFile
	if err := json.Unmarshal(data, &kc); err != nil {
		return pki.CertKey{}, fmt.Errorf("parse the kubeconfig: %w", err)
	}
	if len(kc.Users) != 1 {
		return pki.CertKey{}, errors.New("the kubeconfig has no single user")
	}
	user := kc.Users[0].User
	return pki.CertKey{Certificate: string(user.ClientCertificateData), Key: string(user.ClientKeyData)}, nil
}
