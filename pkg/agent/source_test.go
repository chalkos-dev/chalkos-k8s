package agent

import (
	"errors"
	"net/netip"
	"reflect"
	"testing"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
)

// A peer is reported when the kernel would reach it from an address missing in the node's
// certificates. The node's own member, peers reached from a certificate's address and peers without
// a route are not reported.
func TestWrongSources(t *testing.T) {
	addrs := func(s ...string) []netip.Addr {
		var a []netip.Addr
		for _, x := range s {
			a = append(a, netip.MustParseAddr(x))
		}
		return a
	}
	nodeIPs := addrs("10.0.0.11", "fd00::11")
	// The certificates have the node's addresses and its static ones.
	own := append(addrs("127.0.0.1", "::1", "10.0.0.31"), nodeIPs...)
	routes := map[string]string{
		"10.0.0.12": "10.0.0.11",
		"10.0.0.13": "10.0.0.200",
		"10.0.0.14": "10.0.0.31",
		"fd00::12":  "fd00::5054:ff:fe12:3456",
	}
	var asked []string
	route := func(dst netip.Addr) (netip.Addr, error) {
		asked = append(asked, dst.String())
		src, ok := routes[dst.String()]
		if !ok {
			return netip.Addr{}, errors.New("network is unreachable")
		}
		return netip.MustParseAddr(src), nil
	}
	members := []etcd.Member{
		{Name: "cp1", PeerURLs: []string{"https://10.0.0.11:2380"}},
		{Name: "cp2", PeerURLs: []string{"https://10.0.0.12:2380", "https://[fd00::12]:2380"}},
		{Name: "cp3", PeerURLs: []string{"https://10.0.0.13:2380"}},
		{Name: "cp4", PeerURLs: []string{"https://10.0.0.14:2380"}},
		{ID: 0x5e, PeerURLs: []string{"https://10.0.0.15:2380"}},
		{Name: "named", PeerURLs: []string{"https://cp6.example:2380"}},
	}
	got := wrongSources(members, own, nodeIPs, route)
	want := []WrongSource{
		{Peer: "cp2", Address: "fd00::12", Source: "fd00::5054:ff:fe12:3456", NodeAddress: "fd00::11"},
		{Peer: "cp3", Address: "10.0.0.13", Source: "10.0.0.200", NodeAddress: "10.0.0.11"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("wrongSources:\n%+v\nwant\n%+v", got, want)
	}
	// The route is asked once per address of another member, and not for the node's own address or
	// a host name.
	if want := []string{"10.0.0.12", "fd00::12", "10.0.0.13", "10.0.0.14", "10.0.0.15"}; !reflect.DeepEqual(asked, want) {
		t.Errorf("asked for routes to %v, want %v", asked, want)
	}
	// NodeAddress is empty on a node without an address of the peer's family.
	if got := wrongSources(members[2:3], own, nodeIPs[1:], route); len(got) != 1 || got[0].NodeAddress != "" {
		t.Errorf("without an IPv4 node address: %+v", got)
	}
}

// The initial cluster's members are its names and peer URLs.
func TestInitialMembers(t *testing.T) {
	got := initialMembers("cp1=https://10.0.0.11:2380,cp2=https://[fd00::12]:2380")
	want := []etcd.Member{
		{Name: "cp1", PeerURLs: []string{"https://10.0.0.11:2380"}},
		{Name: "cp2", PeerURLs: []string{"https://[fd00::12]:2380"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("initialMembers = %+v, want %+v", got, want)
	}
}

// When etcd lists no members, a joining node checks the initial cluster it joins with. A node that
// has joined checks nothing, because its initial cluster lists the peers at that time and not the
// current members.
func TestWrongSourcesInitialCluster(t *testing.T) {
	n := kubernetesNode(t, k8s.KindControlPlane, true)
	n.k.hooks.RouteSource = func(netip.Addr) (netip.Addr, error) { return netip.MustParseAddr("192.168.100.50"), nil }
	if err := n.k.state.WriteInitialCluster("n1=https://192.168.100.11:2380,n2=https://192.168.100.12:2380"); err != nil {
		t.Fatal(err)
	}
	want := []WrongSource{{Peer: "n2", Address: "192.168.100.12", Source: "192.168.100.50", NodeAddress: "192.168.100.11"}}
	if got := n.k.wrongSources(nil, true); !reflect.DeepEqual(got, want) {
		t.Errorf("joining: %+v, want %+v", got, want)
	}
	if got := n.k.wrongSources(nil, false); got != nil {
		t.Errorf("joined: %+v, want none", got)
	}
}
