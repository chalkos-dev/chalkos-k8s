// Package kubernetes holds a node's Kubernetes cluster settings and its Kubernetes identity.
package kubernetes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	"github.com/chalkos-dev/chalkos/pkg/dns"
)

// Kinds of Kubernetes nodes.
const (
	KindControlPlane = "controlplane"
	KindWorker       = "worker"
)

// RotationTargetCAs is the group of the Kubernetes CAs. The Kubernetes images declare it, and
// chalkctl rotate <cluster>/cas rotates the CAs in it together.
const RotationTargetCAs = "cas"

// CAsTarget returns the argument of chalkctl rotate for the cluster's Kubernetes CAs:
// <cluster>/cas, or only cas while the cluster is not known.
func CAsTarget(cluster string) string {
	if cluster == "" {
		return RotationTargetCAs
	}
	return cluster + "/" + RotationTargetCAs
}

// Cluster is the node's Kubernetes cluster. translate.Cluster builds it from the node's config and
// the image's Kubernetes facts (image.json). nodeconfig writes it to ClusterFile.
type Cluster struct {
	// Kind is the node's kind: KindControlPlane or KindWorker.
	Kind string `json:"kind"`
	// Endpoint is the API server's URL, such as https://10.0.0.10:6443. Its host is that of the
	// Endpoint referenced in the Cluster document, or else that Endpoint's first address.
	// Kubeconfigs use this URL.
	Endpoint string `json:"endpoint"`
	// EndpointAddresses are the addresses of that Endpoint, in its order. They are used wherever a
	// connection to the API server's endpoint must not depend on DNS, such as certificate renewal.
	// The API server's certificate includes them.
	EndpointAddresses []netip.Addr `json:"endpointAddresses"`
	// EndpointChalkdPort is the port named chalkd of that Endpoint, such as a forwarded port of a
	// load balancer. Workers renew their node certificates through it. It is 0 if the Endpoint
	// declares none.
	EndpointChalkdPort uint16 `json:"endpointChalkdPort,omitempty"`
	// Version is the release of the image's kubelet, such as 1.37.1.
	Version string `json:"version"`
	// APIServerVersion is the Kubernetes version of the API server, such as 1.37.2. It comes from
	// the tag of images.apiServer, without the leading v.
	APIServerVersion               string `json:"apiServerVersion"`
	Domain                         string `json:"domain"`
	AllowSchedulingOnControlPlanes bool   `json:"allowSchedulingOnControlPlanes"`
	// IPFamilies are the address families in which nodes have an address, the primary one first.
	// Empty means ipv4.
	IPFamilies []nodeip.Family `json:"ipFamilies"`
	// PodCIDRs and ServiceCIDRs are the pod and service ranges of each family. DNSIPs are the
	// service addresses of the cluster DNS. NodeCIDRMaskSizes are the prefix lengths of each node's
	// part of the pod range. Only the entries of IPFamilies count.
	PodCIDRs          ByFamily[netip.Prefix] `json:"podCIDRs"`
	ServiceCIDRs      ByFamily[netip.Prefix] `json:"serviceCIDRs"`
	DNSIPs            ByFamily[netip.Addr]   `json:"dnsIPs"`
	NodeCIDRMaskSizes ByFamily[int]          `json:"nodeCIDRMaskSizes"`
	// NodeIP is how nodes without a fixed address choose theirs.
	NodeIP NodeIP `json:"nodeIP"`
	// Flannel is flannel's configuration if it is the pod network, and nil otherwise.
	Flannel *Flannel `json:"flannel"`
	// VIP is the virtual IP that one healthy control-plane node holds at a time.
	VIP VIP `json:"vip"`
	// ServiceAccount holds the settings of the cluster's service-account tokens.
	ServiceAccount ServiceAccount `json:"serviceAccount"`
	// ExtraArgs are extra flags by component name, such as kube-apiserver or kubelet. The kubelet's
	// come from the node's Node document, the others from the Cluster document. A flag name has no
	// leading dashes, starts with a letter or digit, and consists of letters, digits, _, . and -.
	// Protected flags are refused.
	ExtraArgs map[string]map[string]string `json:"extraArgs"`
	Images    Images                       `json:"images"`
	// Container is whether the node runs on chalkos's container platform, as recorded in its image.
	// The kubelet and kube-proxy then do not touch the host's kernel-wide settings and disk.
	// kube-proxy's DaemonSet follows the control plane that renders the add-ons, so either all
	// nodes of a cluster are on the container platform or none.
	Container bool `json:"container,omitempty"`
}

// ByFamily holds one value per address family.
type ByFamily[T any] struct {
	IPv4 T `json:"ipv4"`
	IPv6 T `json:"ipv6"`
}

// Of returns the value of family f.
func (b ByFamily[T]) Of(f nodeip.Family) T {
	if f == nodeip.IPv6 {
		return b.IPv6
	}
	return b.IPv4
}

// NodeIP is how a node chooses its address.
type NodeIP struct {
	// ValidSubnets are the subnets, in CIDR notation, to choose the address from. A leading "!"
	// excludes a subnet. Empty allows any address.
	ValidSubnets []string `json:"validSubnets"`
	// Timeout is how many seconds a node waits for its address.
	Timeout int `json:"timeout"`
}

// Flannel is how flannel connects the nodes' pods.
type Flannel struct {
	// MTU is the MTU that flannel's VXLAN assumes for the network between the nodes. Its VXLAN
	// devices and the pods get 50 less. Zero means the MTU of the interface with the node's
	// address.
	MTU int `json:"mtu"`
	// VXLANSourceSubnets are the ranges flannel's VXLAN must come from. There must be at least one
	// per family, and none may overlap the pod or service ranges. Empty accepts VXLAN from any
	// source.
	VXLANSourceSubnets []netip.Prefix `json:"vxlanSourceSubnets"`
}

// ServiceAccount holds the settings of the cluster's service-account tokens.
type ServiceAccount struct {
	// MaxTokenExpirationSeconds is the longest lifetime of a token the API server issues. It must
	// be between MinMaxTokenExpiration and MaxMaxTokenExpiration.
	MaxTokenExpirationSeconds int64 `json:"maxTokenExpirationSeconds"`
}

// Limits and default of ServiceAccount.MaxTokenExpirationSeconds. The limits are those of the API
// server's --service-account-max-token-expiration, and the default is the one of the Cluster kind.
const (
	MinMaxTokenExpiration     = time.Hour
	MaxMaxTokenExpiration     = (1 << 32) * time.Second
	DefaultMaxTokenExpiration = time.Hour
)

// MaxTokenExpiration is the longest lifetime of a token the API server issues.
func (s ServiceAccount) MaxTokenExpiration() time.Duration {
	return time.Duration(s.MaxTokenExpirationSeconds) * time.Second
}

// VIP is the cluster's virtual IP.
type VIP struct {
	// Addresses are the virtual addresses, at most one per family. Empty means no virtual IP.
	Addresses []netip.Addr `json:"addresses"`
	// Mode is how the holder makes the addresses reachable: VIPModeL2 or VIPModeRouted.
	Mode string `json:"mode"`
	// Interface is the interface for the addresses on this node, from its Node document. Empty
	// means the interface with the node's address of the same family; a routed VIP does not allow
	// this.
	Interface string `json:"interface"`
}

// The VIP's modes.
const (
	// VIPModeL2 adds the VIPs to an interface and announces them with gratuitous ARP and
	// unsolicited neighbour advertisements.
	VIPModeL2 = "l2"
	// VIPModeRouted adds the VIPs to an interface as host addresses and does not announce them on
	// the link. A routing daemon on the node has to announce them.
	VIPModeRouted = "routed"
)

// ReadCluster reads and checks a cluster file.
func ReadCluster(path string) (Cluster, error) {
	return readFile(path, parseCluster)
}

// readFile reads the file at path with parse. Errors of parse include the path.
func readFile[T any](path string, parse func([]byte) (T, error)) (T, error) {
	var zero T
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, err
	}
	v, err := parse(data)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// parseCluster parses and checks a cluster file's contents.
func parseCluster(data []byte) (Cluster, error) {
	var c Cluster
	if err := json.Unmarshal(data, &c); err != nil {
		return Cluster{}, fmt.Errorf("parse: %w", err)
	}
	if err := c.Validate(); err != nil {
		return Cluster{}, err
	}
	return c, nil
}

// Validate checks the cluster file.
func (c Cluster) Validate() error {
	if _, err := parseEndpoint(c.Endpoint); err != nil {
		return err
	}
	if len(c.EndpointAddresses) == 0 {
		return errors.New("the endpoint has no addresses")
	}
	for _, ip := range c.EndpointAddresses {
		if !ip.IsValid() || ip.Zone() != "" {
			return fmt.Errorf("the endpoint's address %q is not an address", ip)
		}
	}
	if err := c.validateExtraArgs(); err != nil {
		return err
	}
	if c.Kind != KindControlPlane && c.Kind != KindWorker {
		return fmt.Errorf("unknown kind %q", c.Kind)
	}
	// CoreDNS's Corefile, the service account issuer and the API server's certificate use the
	// domain exactly as written.
	if !dns.IsName(c.Domain) || strings.Contains(c.Domain, "_") {
		return fmt.Errorf("the cluster domain %q is not a lower-case DNS name without a trailing dot", c.Domain)
	}
	if _, err := nodeip.ParseFilter(c.NodeIP.ValidSubnets); err != nil {
		return fmt.Errorf("nodeIP: %w", err)
	}
	if c.NodeIP.Timeout < 0 {
		return fmt.Errorf("nodeIP: the timeout %d is negative", c.NodeIP.Timeout)
	}
	// The API server refuses to start with a limit outside these bounds. Compare the seconds before
	// converting them, because a large value would overflow a Duration.
	if s := c.ServiceAccount.MaxTokenExpirationSeconds; s < int64(MinMaxTokenExpiration/time.Second) || s > int64(MaxMaxTokenExpiration/time.Second) {
		return fmt.Errorf("serviceAccount: the maximum token expiration of %d seconds is not between %d and %d, as the API server requires",
			c.ServiceAccount.MaxTokenExpirationSeconds, int64(MinMaxTokenExpiration/time.Second), int64(MaxMaxTokenExpiration/time.Second))
	}
	if err := c.validateFamilies(); err != nil {
		return err
	}
	families := c.Families()
	if err := c.validateFlannel(families); err != nil {
		return err
	}
	for _, f := range families {
		if err := c.validateRanges(f); err != nil {
			return err
		}
	}
	if err := c.validateVXLANSources(families); err != nil {
		return err
	}
	if err := c.validateVIP(families); err != nil {
		return err
	}
	return c.validateImages()
}

// validateFamilies refuses unknown and duplicate families.
func (c Cluster) validateFamilies() error {
	for i, f := range c.IPFamilies {
		if _, err := nodeip.ParseFamily(string(f)); err != nil {
			return fmt.Errorf("ipFamilies: %w", err)
		}
		if slices.Contains(c.IPFamilies[:i], f) {
			return fmt.Errorf("ipFamilies: %s is listed twice", f)
		}
	}
	return nil
}

// validateFlannel checks flannel's MTU. Pods get 50 less, which must still be the minimum MTU: 1280
// when IPv6 is in use, 576 otherwise.
func (c Cluster) validateFlannel(families []nodeip.Family) error {
	if c.Flannel == nil || c.Flannel.MTU == 0 {
		return nil
	}
	name, minimum := "IPv4", 576
	if slices.Contains(families, nodeip.IPv6) {
		name, minimum = "IPv6", 1280
	}
	if c.Flannel.MTU < minimum+50 {
		return fmt.Errorf("flannel: the MTU %d is below the minimum of %d: pods get 50 less, and %s needs an MTU of at least %d", c.Flannel.MTU, minimum+50, name, minimum)
	}
	return nil
}

// validateVIP checks the virtual addresses. There may be at most one for each of the cluster's
// families, the mode must be known, and the endpoint's first address must be one of them.
func (c Cluster) validateVIP(families []nodeip.Family) error {
	for _, ip := range c.VIP.Addresses {
		if !ip.IsValid() {
			return errors.New("vip: an address is empty")
		}
		if ip.Zone() != "" {
			return fmt.Errorf("vip: %q is not an address", ip)
		}
	}
	vips := c.VIPAddresses()
	if len(vips) == 0 {
		return nil
	}
	if c.VIP.Mode != VIPModeL2 && c.VIP.Mode != VIPModeRouted {
		return fmt.Errorf("vip: unknown mode %q", c.VIP.Mode)
	}
	if err := onePerFamily("vip", vips, families); err != nil {
		return err
	}
	if ip := c.EndpointAddresses[0].Unmap(); !slices.Contains(vips, ip) {
		return fmt.Errorf("vip: the endpoint %s is none of the virtual addresses", ip)
	}
	return nil
}

// Families returns the address families of the cluster's nodes, the primary one first.
func (c Cluster) Families() []nodeip.Family {
	if len(c.IPFamilies) == 0 {
		return []nodeip.Family{nodeip.IPv4}
	}
	return slices.Clone(c.IPFamilies)
}

// Primary returns the primary address family, the first of IPFamilies. Values that exist for only
// one family, such as the kubernetes service's address, use this family.
func (c Cluster) Primary() nodeip.Family {
	return c.Families()[0]
}

// Loopback returns the primary family's loopback address. The control plane uses it for its own
// connections on a node:
//   - etcd's local listeners and the API server's connection to etcd;
//   - the connections of the controller-manager, the scheduler and chalkd to the API server.
func (c Cluster) Loopback() netip.Addr {
	if c.Primary() == nodeip.IPv6 {
		return netip.IPv6Loopback()
	}
	return netip.AddrFrom4([4]byte{127, 0, 0, 1})
}

// LocalAPIServer returns the URL at which components on a control-plane node reach their own API
// server.
func (c Cluster) LocalAPIServer() string {
	return httpsURL(c.Loopback(), APIServerPort)
}

// LocalEtcd returns the URL at which the API server and chalkd on a control-plane node reach its
// etcd member.
func (c Cluster) LocalEtcd() string {
	return EtcdClientURL(c.Loopback())
}

// VIPAddresses returns the virtual addresses, with IPv4-mapped ones converted to IPv4.
func (c Cluster) VIPAddresses() []netip.Addr {
	var vips []netip.Addr
	for _, ip := range c.VIP.Addresses {
		vips = append(vips, ip.Unmap())
	}
	return vips
}

// parseEndpoint reads an endpoint, an https URL with a host.
func parseEndpoint(endpoint string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("endpoint %q is not an https URL", endpoint)
	}
	return u, nil
}

// EndpointHost returns the host of the endpoint's URL, which is its DNS name or its first address.
// It is empty for an endpoint that Validate refuses.
func (c Cluster) EndpointHost() string {
	u, err := parseEndpoint(c.Endpoint)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// APIServerServiceIP returns the first address of the primary family's service range. It is the
// address of the kubernetes service, which the API server creates only in that family.
func (c Cluster) APIServerServiceIP() netip.Addr {
	return c.ServiceCIDRs.Of(c.Primary()).Masked().Addr().Next()
}

// EndpointAddressList returns the endpoint's addresses, with IPv4-mapped ones converted to IPv4.
func (c Cluster) EndpointAddressList() []netip.Addr {
	out := make([]netip.Addr, len(c.EndpointAddresses))
	for i, ip := range c.EndpointAddresses {
		out[i] = ip.Unmap()
	}
	return out
}

// EndpointName returns the endpoint's DNS name, or "" when its URL has an address.
func (c Cluster) EndpointName() string {
	host := c.EndpointHost()
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	return host
}

// EndpointDialURL returns the endpoint's URL with the host replaced by its first address, so that
// chalkd can join without DNS. The API server's certificate includes every address of the endpoint.
// Without addresses it returns the URL unchanged.
func (c Cluster) EndpointDialURL() string {
	u, err := parseEndpoint(c.Endpoint)
	if err != nil || len(c.EndpointAddresses) == 0 {
		return c.Endpoint
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return "https://" + net.JoinHostPort(c.EndpointAddresses[0].Unmap().String(), port)
}
