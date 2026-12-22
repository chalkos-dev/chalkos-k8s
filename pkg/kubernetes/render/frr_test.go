package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/config"
)

// kubernetesInput returns the input of the output k8s-frr for the node k1. docs are its documents
// by kind, all of k8s.chalkos.dev.
func kubernetesInput(t *testing.T, docs map[string]any) Input {
	t.Helper()
	in := Input{Node: "k1"}
	for kind, list := range docs {
		for _, d := range list.([]any) {
			obj := d.(map[string]any)
			obj["apiVersion"], obj["kind"] = "k8s.chalkos.dev/v1alpha1", kind
			in.Documents = append(in.Documents, config.FromObject(obj))
		}
	}
	config.SortDocuments(in.Documents)
	return in
}

// doc returns a document with the spec, which must include the schema defaults that chalkd would
// fill in.
func doc(name string, spec map[string]any) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": spec}
}

// renderInto runs the renderer given by args, frr or bfd with its mark, and returns the new
// directory it wrote to.
func renderInto(t *testing.T, args []string, in Input) (string, error) {
	t.Helper()
	out := t.TempDir()
	if args[0] == "frr" {
		return out, FRR(in, out)
	}
	return out, BFD(in, args[1], out)
}

// renderedFiles returns the files the renderer writes in name order, each after a line "# <name>".
func renderedFiles(t *testing.T, args []string, in Input) string {
	t.Helper()
	out, err := renderInto(t, args, in)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(out, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString("# " + e.Name() + "\n" + string(data))
	}
	return b.String()
}

// renderedFile returns the file with the name that the renderer writes.
func renderedFile(t *testing.T, args []string, in Input, name string) string {
	t.Helper()
	out, err := renderInto(t, args, in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// renderFRR returns the error of rendering the output k8s-frr.
func renderFRR(t *testing.T, in Input) error {
	t.Helper()
	_, err := renderInto(t, []string{"frr"}, in)
	return err
}

func speaker(spec map[string]any) []any { return []any{doc("bgp", spec)} }

// An unnumbered peer on two interfaces gets a session on each, with both families and BFD. The
// default routes are imported. Only routes that the node originates are announced, including the
// connected routes of the export interface. Both interfaces send router advertisements, but these
// do not offer a default router.
func TestKubernetesFRRUnnumbered(t *testing.T) {
	got := renderedFile(t, []string{"frr"}, kubernetesInput(t, map[string]any{
		"BGPSpeaker": speaker(map[string]any{"asn": 65001, "routerID": "0.0.0.11", "export": map[string]any{"interfaces": []string{"node0"}}}),
		"BGPPeer":    []any{doc("fabric", map[string]any{"asn": 65000, "address": nil, "interfaces": []string{"fabric1", "fabric0"}, "password": nil, "bfd": true, "import": "default"})},
	}), "frr.conf")
	want := `! FRR's config, rendered by chalkos-k8s render frr. frr.service fills in the passwords, and
! chalkos-router-frr reload applies the changes.
frr defaults traditional
hostname k1
log syslog informational
service integrated-vtysh-config
!
ip prefix-list default-ipv4 seq 5 permit 0.0.0.0/0
ipv6 prefix-list default-ipv6 seq 5 permit ::/0
!
bgp as-path access-list local seq 5 permit ^$
!
route-map announce permit 10
 match as-path local
exit
route-map export permit 10
 match interface node0
exit
route-map import-ipv4 permit 10
 match ip address prefix-list default-ipv4
exit
route-map import-ipv6 permit 10
 match ipv6 address prefix-list default-ipv6
exit
route-map import-none deny 10
exit
!
interface fabric0
 ipv6 nd ra-lifetime 0
exit
interface fabric1
 ipv6 nd ra-lifetime 0
exit
!
router bgp 65001
 bgp router-id 0.0.0.11
 no bgp default ipv4-unicast
 neighbor peer-fabric peer-group
 neighbor peer-fabric remote-as 65000
 neighbor peer-fabric bfd
 neighbor peer-fabric timers connect 10
 neighbor fabric1 interface peer-group peer-fabric
 neighbor fabric0 interface peer-group peer-fabric
 !
 address-family ipv4 unicast
  redistribute connected route-map export
  maximum-paths 16
  neighbor peer-fabric activate
  neighbor peer-fabric route-map import-ipv4 in
  neighbor peer-fabric route-map announce out
 exit-address-family
 !
 address-family ipv6 unicast
  redistribute connected route-map export
  maximum-paths 16
  neighbor peer-fabric activate
  neighbor peer-fabric route-map import-ipv6 in
  neighbor peer-fabric route-map announce out
 exit-address-family
exit
!
end
`
	if got != want {
		t.Errorf("frr.conf:\n%s\nwant:\n%s", got, want)
	}
}

// This config has several kinds of peers but no unnumbered session:
//   - An IPv4 peer carries only IPv4.
//   - An IPv6 peer bound to an interface carries both families, with extended next hops.
//   - An IPv6 peer without an interface, a second switch on eth0's subnet, carries only IPv6 and
//     has no extended next hops.
//
// Because there are no unnumbered sessions, bgpd sends no router advertisements, which would
// advertise the interface's prefixes as on-link. A password is written as a placeholder. A speaker
// without a router ID uses the Node's first IPv4 address. Routes installed by BGP use the Node's
// address of their family as their source.
func TestKubernetesFRRAddresses(t *testing.T) {
	got := renderedFile(t, []string{"frr"}, kubernetesInput(t, map[string]any{
		"Node":       []any{doc("default", map[string]any{"nodeIP": map[string]any{"addresses": []string{"2001:db8::11", "192.0.2.11"}}})},
		"BGPSpeaker": speaker(map[string]any{"asn": 65001, "routerID": nil, "export": map[string]any{"interfaces": []string{"eth0"}}}),
		"BGPPeer": []any{
			doc("tor-v4", map[string]any{"asn": 65000, "address": "192.0.2.1", "interfaces": nil, "password": nil, "bfd": false, "import": "none"}),
			doc("tor-v6", map[string]any{"asn": 65000, "address": "2001:db8::1", "interfaces": []string{"eth0"}, "password": map[string]any{"secretRef": map[string]any{"name": "bgp", "key": "password"}}, "bfd": true, "import": "default"}),
			doc("tor-b", map[string]any{"asn": 65002, "address": "2001:db8::2", "interfaces": nil, "password": nil, "bfd": true, "import": "default"}),
		},
	}), "frr.conf")
	for _, want := range []string{
		"\nrouter bgp 65001\n bgp router-id 192.0.2.11\n no bgp default ipv4-unicast\n no bgp ipv6-auto-ra\n neighbor peer-tor-b peer-group\n",
		" neighbor peer-tor-v4 remote-as 65000\n neighbor peer-tor-v4 disable-connected-check\n neighbor peer-tor-v4 timers connect 10\n neighbor 192.0.2.1 peer-group peer-tor-v4\n",
		" neighbor peer-tor-v6 password @secret_bgp.password@\n neighbor peer-tor-v6 bfd\n neighbor peer-tor-v6 disable-connected-check\n neighbor peer-tor-v6 timers connect 10\n neighbor peer-tor-v6 capability extended-nexthop\n neighbor 2001:db8::1 peer-group peer-tor-v6\n neighbor 2001:db8::1 interface eth0\n",
		" neighbor peer-tor-b disable-connected-check\n neighbor peer-tor-b timers connect 10\n neighbor 2001:db8::2 peer-group peer-tor-b\n",
		"  neighbor peer-tor-v4 activate\n  neighbor peer-tor-v4 route-map import-none in\n",
		"  neighbor peer-tor-v6 activate\n  neighbor peer-tor-v6 route-map import-ipv4 in\n",
		" address-family ipv6 unicast\n  redistribute connected route-map export\n  maximum-paths 16\n  neighbor peer-tor-b activate\n",
		"  neighbor peer-tor-b activate\n  neighbor peer-tor-b route-map import-ipv6 in\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("frr.conf lacks:\n%s\nin:\n%s", want, got)
		}
	}
	if want := "route-map import-none deny 10\nexit\n!\nroute-map source-ipv4 permit 10\n set src 192.0.2.11\nexit\nip protocol bgp route-map source-ipv4\n!\n" +
		"route-map source-ipv6 permit 10\n set src 2001:db8::11\nexit\nipv6 protocol bgp route-map source-ipv6\n!\nrouter bgp"; !strings.Contains(got, want) {
		t.Errorf("frr.conf lacks the Node's addresses as the sources of BGP's routes:\n%s\nin:\n%s", want, got)
	}
	if strings.Contains(got, "\ninterface ") {
		t.Errorf("frr.conf configures router advertisements without unnumbered sessions:\n%s", got)
	}
	ipv4, ipv6, _ := strings.Cut(got, " address-family ipv6")
	if strings.Contains(got, "peer-tor-v4 capability") || strings.Contains(ipv6, "peer-tor-v4") {
		t.Errorf("the IPv4 peer has extended next hops or IPv6 routes:\n%s", got)
	}
	if strings.Contains(got, "peer-tor-b capability") || strings.Contains(ipv4[strings.Index(ipv4, " address-family ipv4"):], "peer-tor-b") {
		t.Errorf("the IPv6 peer without an interface has extended next hops or IPv4 routes:\n%s", got)
	}
}

// An interface with sessions of several peers gets one interface block. With an unnumbered session,
// bgpd sends router advertisements on the links of the bound sessions too.
func TestKubernetesFRRInterfacesOnce(t *testing.T) {
	got := renderedFile(t, []string{"frr"}, kubernetesInput(t, map[string]any{
		"BGPSpeaker": speaker(map[string]any{"asn": 65001, "routerID": "0.0.0.11", "export": map[string]any{"interfaces": []string{"node0"}}}),
		"BGPPeer": []any{
			doc("a", map[string]any{"asn": 65000, "address": "2001:db8::1", "interfaces": []string{"eth1"}, "password": nil, "bfd": true, "import": "default"}),
			doc("b", map[string]any{"asn": 65000, "address": "2001:db8::2", "interfaces": []string{"eth1"}, "password": nil, "bfd": true, "import": "default"}),
			doc("c", map[string]any{"asn": 65000, "address": nil, "interfaces": []string{"eth1", "eth0"}, "password": nil, "bfd": true, "import": "default"}),
		},
	}), "frr.conf")
	if want := "!\ninterface eth0\n ipv6 nd ra-lifetime 0\nexit\ninterface eth1\n ipv6 nd ra-lifetime 0\nexit\n!\nrouter bgp"; !strings.Contains(got, want) || strings.Count(got, "\ninterface eth1\n") != 1 || strings.Contains(got, "ipv6-auto-ra") {
		t.Errorf("frr.conf lacks:\n%s\nonce in:\n%s", want, got)
	}
}

// Without a BGPSpeaker the node runs no BGP. BGPPeers without a BGPSpeaker are an internal error.
func TestKubernetesFRRWithoutSpeaker(t *testing.T) {
	got := renderedFile(t, []string{"frr"}, kubernetesInput(t, map[string]any{}), "frr.conf")
	if !strings.HasSuffix(got, "service integrated-vtysh-config\n!\nend\n") || strings.Contains(got, "router bgp") {
		t.Errorf("frr.conf without a speaker:\n%s", got)
	}
	err := renderFRR(t, kubernetesInput(t, map[string]any{
		"BGPPeer": []any{doc("fabric", map[string]any{"asn": 65000, "interfaces": []string{"eth0"}, "bfd": true, "import": "default"})},
	}))
	if err == nil || !strings.Contains(err.Error(), "internal error: the config holds BGPPeer documents but no BGPSpeaker") {
		t.Errorf("peers without a speaker: %v", err)
	}
}

// The renderer checks everything that is written to frr.conf without quotes. The schemas and rules
// normally refuse such input earlier.
func TestKubernetesFRRGuards(t *testing.T) {
	// peer returns an unnumbered peer on eth0, with the given fields replaced.
	peer := func(fields map[string]any) map[string]any {
		m := map[string]any{"asn": 65000, "address": nil, "interfaces": []string{"eth0"}, "password": nil, "bfd": true, "import": "default"}
		for k, v := range fields {
			m[k] = v
		}
		return m
	}
	withRouterID := map[string]any{"asn": 65001, "routerID": "0.0.0.11", "export": map[string]any{"interfaces": []string{"eth0"}}}
	for name, c := range map[string]struct {
		speaker map[string]any
		peer    map[string]any
		name    string
		want    string
	}{
		"an interface with a space":      {withRouterID, peer(map[string]any{"interfaces": []string{"eth0 x"}}), "fabric", "is no interface name"},
		"a link-local address":           {withRouterID, peer(map[string]any{"address": "fe80::1", "interfaces": nil}), "fabric", "is no neighbour's address"},
		"an address on two interfaces":   {withRouterID, peer(map[string]any{"address": "2001:db8::1", "interfaces": []string{"eth0", "eth1"}}), "fabric", "binds one session to one"},
		"neither address nor interfaces": {withRouterID, peer(map[string]any{"interfaces": nil}), "fabric", "names neither an address nor interfaces"},
		"a peer of another name":         {withRouterID, peer(nil), "Fabric", "is no peer group's name"},
		"an import of other routes":      {withRouterID, peer(map[string]any{"import": "all"}), "fabric", "neither default nor none"},
		"a password of a bad key":        {withRouterID, peer(map[string]any{"password": map[string]any{"secretRef": map[string]any{"name": "bgp", "key": "a b"}}}), "fabric", "letters, digits"},
		"no router ID":                   {map[string]any{"asn": 65001, "routerID": nil, "export": map[string]any{"interfaces": []string{"eth0"}}}, peer(nil), "fabric", "gives no routerID"},
		"an export glob":                 {map[string]any{"asn": 65001, "routerID": "0.0.0.11", "export": map[string]any{"interfaces": []string{"eth*"}}}, peer(nil), "fabric", "is no interface name"},
	} {
		t.Run(name, func(t *testing.T) {
			err := renderFRR(t, kubernetesInput(t, map[string]any{
				"BGPSpeaker": speaker(c.speaker),
				"BGPPeer":    []any{doc(c.name, c.peer)},
			}))
			if err == nil || !strings.Contains(err.Error(), "internal error") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want an internal error with %q", err, c.want)
			}
		})
	}
}

// With a speaker the output has the marker that FRR's units need to start. Without one it does not.
func TestKubernetesFRRSpeakerMarker(t *testing.T) {
	with := renderedFiles(t, []string{"frr"}, kubernetesInput(t, map[string]any{
		"BGPSpeaker": speaker(map[string]any{"asn": 65001, "routerID": "0.0.0.11", "export": map[string]any{"interfaces": []string{"node0"}}}),
	}))
	if !strings.Contains(with, "# speaker\n") {
		t.Errorf("a speaker's output lacks the marker:\n%s", with)
	}
	if without := renderedFiles(t, []string{"frr"}, kubernetesInput(t, map[string]any{})); strings.Contains(without, "# speaker\n") {
		t.Errorf("an output without a speaker holds the marker:\n%s", without)
	}
}

// The BFD table marks UDP port 3784 only from peers with bfd, in the order of their names. A rule
// matches the peer's address, also with its interface, or only the interfaces of an unnumbered
// session. Without a speaker the output has no table.
func TestKubernetesBFD(t *testing.T) {
	args := []string{"bfd", "0x08000000"}
	got := renderedFiles(t, args, kubernetesInput(t, map[string]any{
		"BGPSpeaker": speaker(map[string]any{"asn": 65001, "routerID": "0.0.0.11", "export": map[string]any{"interfaces": []string{"node0"}}}),
		"BGPPeer": []any{
			doc("fabric", map[string]any{"asn": 65000, "address": nil, "interfaces": []string{"fabric1", "fabric0"}, "password": nil, "bfd": true, "import": "default"}),
			doc("bound", map[string]any{"asn": 65000, "address": "2001:db8::1", "interfaces": []string{"eth1"}, "password": nil, "bfd": true, "import": "default"}),
			doc("remote", map[string]any{"asn": 65002, "address": "192.0.2.1", "interfaces": nil, "password": nil, "bfd": true, "import": "none"}),
			doc("quiet", map[string]any{"asn": 65003, "address": "192.0.2.2", "interfaces": nil, "password": nil, "bfd": false, "import": "none"}),
		},
	}))
	want := `# bfd.nft
table inet k8s-bfd
delete table inet k8s-bfd
table inet k8s-bfd {
  chain input {
    type filter hook input priority filter - 1; policy accept;
    meta mark & 0x08000000 == 0x08000000 meta mark set meta mark ^ 0x08000000
    iifname { "eth1" } ip6 saddr 2001:db8::1 udp dport 3784 meta mark set meta mark | 0x08000000 comment "BGPPeer bound"
    iifname { "fabric1", "fabric0" } udp dport 3784 meta mark set meta mark | 0x08000000 comment "BGPPeer fabric"
    ip saddr 192.0.2.1 udp dport 3784 meta mark set meta mark | 0x08000000 comment "BGPPeer remote"
  }
  chain clear {
    type filter hook input priority filter + 1; policy accept;
    meta mark & 0x08000000 == 0x08000000 meta mark set meta mark ^ 0x08000000
  }
}
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := renderedFiles(t, args, kubernetesInput(t, map[string]any{})); got != "" {
		t.Errorf("without a speaker:\n%s", got)
	}
}
