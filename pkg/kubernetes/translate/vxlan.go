package translate

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/identity"
)

// OpenVXLAN reports whether the nodes run flannel without vxlanSourceSubnets in the Flannel
// document. Every node then accepts VXLAN from any source. documents returns a node's documents.
// Nodes whose documents cannot be read are skipped.
//
// It relies on Endpoint having checked that all nodes have the same Cluster and Flannel documents.
// A Cluster document has an image for flannel only on a flannel image.
//
// suggested are prefixes that cover the addresses with which the nodes register, sorted by address.
// For a static address this is its network, and for an address in no static network the address
// itself. For a node that picks its address at boot these are the subnets it picks from.
func OpenVXLAN(nodes []string, documents func(name string) ([]config.Document, error)) (open bool, suggested []netip.Prefix) {
	for _, n := range nodes {
		list, err := documents(n)
		if err != nil {
			continue
		}
		docs := config.Documents(list)
		var k clusterSpec
		kdoc, ok := docs.Single(API, "Cluster")
		if !ok || kdoc.DecodeSpec(&k) != nil || k.Images.Flannel == "" {
			continue
		}
		var f flannelSpec
		if d, ok := docs.Single(API, "Flannel"); ok && (d.DecodeSpec(&f) != nil || len(f.VXLANSourceSubnets) > 0) {
			return false, nil
		}
		open = true
		for _, p := range nodePrefixes(docs, k) {
			if !slices.Contains(suggested, p) {
				suggested = append(suggested, p)
			}
		}
	}
	slices.SortFunc(suggested, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return open, suggested
}

// nodePrefixes returns the prefixes that cover the addresses with which the node of docs registers
// in the cluster of spec k. The addresses are chosen as in nodeIPs.
func nodePrefixes(docs config.Documents, k clusterSpec) []netip.Prefix {
	var node nodeSpec
	if d, ok := docs.Single(API, "Node"); ok && d.DecodeSpec(&node) != nil {
		return nil
	}
	id := identity.Identity{Network: config.NetworkMap(docs)}
	static := id.StaticPrefixes()
	subnets := k.NodeIP.ValidSubnets
	if node.NodeIP.ValidSubnets != nil {
		subnets = node.NodeIP.ValidSubnets
	}
	ips := node.NodeIP.Addresses
	if ips == nil {
		if len(subnets) > 0 {
			var out []netip.Prefix
			for _, s := range subnets {
				if p, err := netip.ParsePrefix(s); err == nil && !strings.HasPrefix(s, "!") {
					out = append(out, p.Masked())
				}
			}
			return out
		}
		ips = defaultNodeIPs(id.StaticAddresses(), kubernetes.Cluster{IPFamilies: k.IPFamilies}.Families(), nil)
	}
	var out []netip.Prefix
	for _, a := range ips {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		p := netip.PrefixFrom(ip, ip.BitLen())
		if i := slices.IndexFunc(static, func(s netip.Prefix) bool { return s.Addr() == ip }); i >= 0 {
			p = static[i].Masked()
		}
		out = append(out, p)
	}
	return out
}
