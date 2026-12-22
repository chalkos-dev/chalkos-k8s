package kubernetes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
)

// Node is this node as described by its settings.
type Node struct {
	// Name is the node's name in the cluster and in Kubernetes.
	Name string
	// Hostname is the node's host name, which may differ from its name.
	Hostname string
	// FixedIPs are the node's fixed addresses, at most one per family. For the other families, the
	// node picks an address at boot.
	FixedIPs []netip.Addr
	// IPs are the addresses the node picked at boot, one per family, starting with the primary
	// family's. They are empty in a node read from its settings.
	IPs []netip.Addr
	// ValidSubnets are the subnets the node picks its address from. Nil means its cluster's.
	ValidSubnets []string
	// Addresses are the node's static addresses.
	Addresses []netip.Addr
	// ProviderID is the provider ID with which the kubelet registers the node, or "" for none.
	ProviderID string
	Labels     map[string]string
	Taints     []Taint
}

// NodeSettings are the node's Kubernetes settings. The output k8s-cluster renders them from the
// node's documents to NodeFile.
type NodeSettings struct {
	// NodeName is the node's name in the cluster. Its Node object and kubelet certificates have
	// this name.
	NodeName string `json:"nodeName"`
	// Hostname is the host name from the node's Host document. Empty means the node's name.
	Hostname string `json:"hostname"`
	// NodeIPs are the node's fixed addresses, at most one per family. For the other families, the
	// node picks an address at boot.
	NodeIPs []string `json:"nodeIPs"`
	// ValidSubnets are the subnets the node picks its addresses from. Nil means its cluster's.
	ValidSubnets []string `json:"validSubnets"`
	// Addresses are the static addresses of the node's Network documents.
	Addresses []string `json:"addresses"`
	// ProviderID is the provider ID with which the kubelet registers the node, or "" for none.
	ProviderID string            `json:"providerID,omitempty"`
	Labels     map[string]string `json:"labels"`
	Taints     []Taint           `json:"taints"`
}

// Taint is a Kubernetes taint applied to the node.
type Taint struct {
	Key string `json:"key"`
	// Value is empty for a taint without a value.
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

// ReadNode reads the node from the file NodeFile.
func ReadNode(path string) (Node, error) {
	return readFile(path, ParseNode)
}

// ParseNode reads the node from its settings. IPv4-mapped addresses are converted to IPv4.
func ParseNode(data []byte) (Node, error) {
	var k NodeSettings
	if err := json.Unmarshal(data, &k); err != nil {
		return Node{}, fmt.Errorf("parse the node's settings: %w", err)
	}
	if k.NodeName == "" {
		return Node{}, errors.New("the settings name no Kubernetes node")
	}
	n := Node{Name: k.NodeName, Hostname: k.Hostname, ValidSubnets: k.ValidSubnets, ProviderID: k.ProviderID, Labels: k.Labels, Taints: k.Taints}
	for _, s := range k.NodeIPs {
		ip, err := netip.ParseAddr(s)
		if err != nil || ip.Zone() != "" {
			return Node{}, fmt.Errorf("nodeIPs: %q is not an address", s)
		}
		n.FixedIPs = append(n.FixedIPs, ip.Unmap())
	}
	if _, err := nodeip.ParseFilter(n.ValidSubnets); err != nil {
		return Node{}, err
	}
	for _, a := range k.Addresses {
		if ip, err := netip.ParseAddr(a); err == nil && ip.Zone() == "" {
			n.Addresses = append(n.Addresses, ip.Unmap())
		}
	}
	return n, nil
}

// CertificateIPs returns the addresses the node picked and its static addresses, without
// duplicates.
func (n Node) CertificateIPs() []netip.Addr {
	var ips []netip.Addr
	for _, ip := range append(slices.Clone(n.IPs), n.Addresses...) {
		if !slices.Contains(ips, ip) {
			ips = append(ips, ip)
		}
	}
	return ips
}

// NodeIPSelector returns how node n picks its addresses, one for each of the cluster's families. It
// takes its fixed address of the family. Without one, it takes the first address in the node's own
// subnets, or in the cluster's if it has none.
//
// Addresses in the pod and service ranges of any family are never picked. The endpoint's and the
// virtual addresses are picked only if no other address matches.
func (c Cluster) NodeIPSelector(n Node) (nodeip.Selector, error) {
	families := c.Families()
	subnets := c.NodeIP.ValidSubnets
	if n.ValidSubnets != nil {
		subnets = n.ValidSubnets
	}
	filter, err := nodeip.ParseFilter(subnets)
	if err != nil {
		return nodeip.Selector{}, err
	}
	// flannel uses the interface with the primary family's address for every family.
	s := nodeip.Selector{Families: families, Filter: filter, SameInterface: c.Flannel != nil && len(families) > 1}
	s.Fixed = slices.Clone(n.FixedIPs)
	if err := onePerFamily("nodeIPs", s.Fixed, families); err != nil {
		return nodeip.Selector{}, err
	}
	s.Reserved = append(c.PodCIDRList(), c.ServiceCIDRList()...)
	// Use the endpoint's addresses and never resolve its host name. The name's address may change,
	// and the node may not reach DNS yet.
	s.Last = append(s.Last, c.EndpointAddressList()...)
	s.Last = append(s.Last, c.VIPAddresses()...)
	return s, nil
}
