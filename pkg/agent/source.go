package agent

import (
	"net/netip"
	"net/url"
	"slices"
	"strings"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
)

// SourceAddressDocs explains why a node connects to the other nodes from its node address, and how
// to set that up.
const SourceAddressDocs = "https://k8s.chalkos.dev/how-it-works/networking/#nodes-connect-from-their-node-address"

// WrongSource is an address of another etcd member that the node reaches from a source address
// missing in its certificates. etcd refuses a peer that connects from such an address.
type WrongSource struct {
	// Peer is the member's name. A member that has not started has no name, so its ID and peer URLs
	// are used.
	Peer    string `json:"peer"`
	Address string `json:"address"`
	// Source is the address the kernel picks for the connection. NodeAddress is the node's address
	// of the same family, or "" if it has none.
	Source      string `json:"source"`
	NodeAddress string `json:"nodeAddress"`
}

// wrongSources returns the other members' addresses that the node would reach from a source address
// not in own, the addresses in the node's certificates. It asks route once for each address in the
// members' peer URLs. nodeIPs are the node's addresses, one per family.
//
// A member at an address in own is the node itself and is skipped. An address without a route is
// left out, because the node cannot reach it from any address.
func wrongSources(members []etcd.Member, own, nodeIPs []netip.Addr, route func(netip.Addr) (netip.Addr, error)) []WrongSource {
	var wrong []WrongSource
	for _, m := range members {
		for _, u := range m.PeerURLs {
			ip, ok := peerAddress(u)
			if !ok || slices.Contains(own, ip) {
				continue
			}
			src, err := route(ip)
			if err != nil || slices.Contains(own, src) {
				continue
			}
			w := WrongSource{Peer: m.String(), Address: ip.String(), Source: src.String()}
			if i := slices.IndexFunc(nodeIPs, func(a netip.Addr) bool { return a.Is4() == ip.Is4() }); i >= 0 {
				w.NodeAddress = nodeIPs[i].String()
			}
			wrong = append(wrong, w)
		}
	}
	return wrong
}

// peerAddress returns the address of a peer URL. ok is false when its host is a name.
func peerAddress(peerURL string) (netip.Addr, bool) {
	u, err := url.Parse(peerURL)
	if err != nil {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return ip.Unmap(), err == nil
}

// initialMembers returns the members of the initial cluster the node joined with. The format is
// that of etcd's --initial-cluster, "name=url,...".
func initialMembers(initial string) []etcd.Member {
	var members []etcd.Member
	for entry := range strings.SplitSeq(initial, ",") {
		if name, u, ok := strings.Cut(entry, "="); ok {
			members = append(members, etcd.Member{Name: name, PeerURLs: []string{u}})
		}
	}
	return members
}

// wrongSources checks the source addresses towards the members. A joining node whose etcd listed no
// members checks those of its initial cluster instead, because a member that cannot reach the
// others may never start. The initial cluster is out of date on a node that has joined, so without
// members it finds nothing there. It also finds nothing when the node's addresses cannot be read.
func (k *side) wrongSources(members []etcd.Member, joining bool) []WrongSource {
	if members == nil {
		if !joining {
			return nil
		}
		initial, err := k.state.ReadInitialCluster()
		if err != nil {
			return nil
		}
		members = initialMembers(initial)
	}
	n, err := k8s.ReadNode(k.state.NodeFile)
	if err != nil {
		return nil
	}
	if n.IPs, err = k.state.ReadNodeIPs(); err != nil {
		return nil
	}
	return wrongSources(members, n.CertificateIPs(), n.IPs, k.hooks.RouteSource)
}
