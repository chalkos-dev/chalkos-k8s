package node

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// writeKubeletFiles installs the kubelet's client certificate cert and writes the cluster's CA, the
// kubelet's flags and its configuration. It does not write the kubeconfig, because that file starts
// the kubelet.
func (s State) writeKubeletFiles(in inputs, cert pki.CertKey, now time.Time) error {
	if err := s.installKubeletClient(in.secrets.CA, cert, in.node.Name, now); err != nil {
		return err
	}
	if err := os.MkdirAll(s.KubeletDir(), 0o755); err != nil {
		return err
	}
	config, err := json.Marshal(kubeletConfig(s.Paths, in.cluster))
	if err != nil {
		return err
	}
	for path, data := range map[string][]byte{
		s.KubeletCA():                          []byte(in.secrets.CABundle()),
		filepath.Join(s.KubeletDir(), "flags"): []byte("KUBELET_ARGS=" + strings.Join(kubeletFlags(in.cluster, in.node), " ") + "\n"),
		s.KubeletConfig():                      config,
	} {
		if err := atomicfile.WriteFile(path, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// kubeletConfiguration is the kubelet's configuration file, with its fields in key order.
type kubeletConfiguration struct {
	APIVersion     string `json:"apiVersion"`
	Authentication struct {
		Anonymous enabled `json:"anonymous"`
		Webhook   enabled `json:"webhook"`
		X509      struct {
			ClientCAFile string `json:"clientCAFile"`
		} `json:"x509"`
	} `json:"authentication"`
	Authorization struct {
		Mode string `json:"mode"`
	} `json:"authorization"`
	CgroupDriver             string   `json:"cgroupDriver"`
	ClusterDNS               []string `json:"clusterDNS"`
	ClusterDomain            string   `json:"clusterDomain"`
	ContainerRuntimeEndpoint string   `json:"containerRuntimeEndpoint"`
	// EvictionHard is set only on the container platform.
	EvictionHard map[string]string `json:"evictionHard,omitempty"`
	// FailSwapOn is set only on the container platform.
	FailSwapOn *bool `json:"failSwapOn,omitempty"`
	// ImageGCHighThresholdPercent is set only on the container platform.
	ImageGCHighThresholdPercent *int   `json:"imageGCHighThresholdPercent,omitempty"`
	Kind                        string `json:"kind"`
	ProtectKernelDefaults       bool   `json:"protectKernelDefaults"`
	ReadOnlyPort                int    `json:"readOnlyPort"`
	ResolvConf                  string `json:"resolvConf"`
	RotateCertificates          bool   `json:"rotateCertificates"`
	ServerTLSBootstrap          bool   `json:"serverTLSBootstrap"`
	StaticPodPath               string `json:"staticPodPath"`
	TLSMinVersion               string `json:"tlsMinVersion"`
}

type enabled struct {
	Enabled bool `json:"enabled"`
}

// kubeletConfig returns the kubelet's configuration for the cluster.
func kubeletConfig(p Paths, c kubernetes.Cluster) kubeletConfiguration {
	config := kubeletConfiguration{
		APIVersion:    "kubelet.config.k8s.io/v1beta1",
		Kind:          "KubeletConfiguration",
		ReadOnlyPort:  0,
		TLSMinVersion: "VersionTLS12",
		// The kubelet does not change kernel tunables itself, but refuses to start if they do not
		// have the values it needs.
		ProtectKernelDefaults:    true,
		CgroupDriver:             "systemd",
		ClusterDNS:               []string{c.DNSIPs.Of(c.Primary()).String()},
		ClusterDomain:            c.Domain,
		ContainerRuntimeEndpoint: "unix:///run/containerd/containerd.sock",
		// The kubelet renews the client certificate it got from chalkos. It requests the serving
		// certificate from the cluster, and chalkd on the control plane approves it.
		RotateCertificates: true,
		ServerTLSBootstrap: true,
		StaticPodPath:      p.Manifests(),
		// Pods cannot reach the stub resolver at 127.0.0.53.
		ResolvConf: "/run/systemd/resolve/resolv.conf",
	}
	config.Authentication.Anonymous.Enabled = false
	config.Authentication.Webhook.Enabled = true
	config.Authentication.X509.ClientCAFile = p.KubeletCA()
	config.Authorization.Mode = "Webhook"
	if c.Container {
		// A container node runs on its host's kernel and disk, like the nodes of kind. Swap is up
		// to the host. Other files fill the host's disk too, so the kubelet must not evict pods or
		// collect images based on disk usage.
		//
		// ProtectKernelDefaults stays set. The container cannot write the kernel's tunables, so the
		// kubelet checks them and reports the value it needs.
		config.FailSwapOn = new(false)
		config.EvictionHard = map[string]string{"imagefs.available": "0%", "nodefs.available": "0%", "nodefs.inodesFree": "0%"}
		config.ImageGCHighThresholdPercent = new(100)
	}
	return config
}

// kubeletFlags returns the kubelet's node-specific flags (its name, addresses, provider ID, labels
// and taints), followed by the cluster's extra kubelet flags sorted by name. The extra flags come
// last and override chalkos's. Cluster.Validate refuses the protected ones. Control-plane nodes are
// tainted unless the cluster allows workloads on them.
func kubeletFlags(c kubernetes.Cluster, n kubernetes.Node) []string {
	flags := []string{"--hostname-override=" + n.Name}
	if len(n.IPs) > 0 {
		flags = append(flags, "--node-ip="+strs.Join(n.IPs, ","))
	}
	if n.ProviderID != "" {
		flags = append(flags, "--provider-id="+n.ProviderID)
	}
	var labels []string
	for k, v := range n.Labels {
		labels = append(labels, k+"="+v)
	}
	slices.Sort(labels)
	if len(labels) > 0 {
		flags = append(flags, "--node-labels="+strings.Join(labels, ","))
	}
	var taints []string
	if c.Kind == kubernetes.KindControlPlane && !c.AllowSchedulingOnControlPlanes {
		taints = append(taints, "node-role.kubernetes.io/control-plane:NoSchedule")
	}
	for _, t := range n.Taints {
		taints = append(taints, (&corev1.Taint{Key: t.Key, Value: t.Value, Effect: corev1.TaintEffect(t.Effect)}).ToString())
	}
	if len(taints) > 0 {
		flags = append(flags, "--register-with-taints="+strings.Join(taints, ","))
	}
	extra := c.ExtraArgs["kubelet"]
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		flags = append(flags, "--"+name+"="+extra[name])
	}
	return flags
}

// installKubeletClient puts the certificate into the kubelet's certificate store. It keeps the
// stored certificate if the kubelet renewed it itself, it is trusted and it expires later.
func (s State) installKubeletClient(ca pki.CertKey, ck pki.CertKey, node string, now time.Time) error {
	cert, _, err := ck.Parse()
	if err != nil {
		return fmt.Errorf("kubelet client certificate: %w", err)
	}
	switch err := checkRenewedClient(s.KubeletClient(), ca, cert, node, now); {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		log.Printf("kubelet: installing the delivered client certificate instead of %s: %v", s.KubeletClient(), err)
	}
	if err := os.MkdirAll(s.KubeletPKI, 0o700); err != nil {
		return err
	}
	// A single file that is replaced atomically. The kubelet writes renewed certificates next to
	// it.
	name := "kubelet-client-chalkos.pem"
	if err := atomicfile.WriteFile(filepath.Join(s.KubeletPKI, name), []byte(ck.Certificate+ck.Key), 0o600); err != nil {
		return err
	}
	// The kubelet's store follows this link, and refuses to replace a file that is not a link.
	tmp := s.KubeletClient() + ".chalkos"
	os.Remove(tmp)
	if err := os.Symlink(name, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, s.KubeletClient())
}

// checkRenewedClient returns nil if the kubelet's current client certificate in path should be
// kept. It must be issued by ca for node, have its own key, be valid now and expire after want.
// Errors never include the file's contents.
func checkRenewedClient(path string, ca pki.CertKey, want *x509.Certificate, node string, now time.Time) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// The kubelet stores the certificate and its key in one file. X509KeyPair also checks that the
	// key belongs to the certificate, in any key encoding.
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return fmt.Errorf("not a certificate with its key: %w", err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	roots, err := pki.BundlePool(ca.Certificate)
	if err != nil {
		return fmt.Errorf("the cluster CA: %w", err)
	}
	switch got, err := kpki.VerifyKubeletClient(cert, roots, now); {
	case err != nil:
		return err
	case got != node:
		return fmt.Errorf("the certificate is for node %q, want %s", got, node)
	}
	if !cert.NotAfter.After(want.NotAfter) {
		return errors.New("it expires no later than the delivered certificate")
	}
	return nil
}
