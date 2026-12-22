package hooks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/hook/display"
	"github.com/chalkos-dev/chalkos/pkg/tool/tooltest"
)

// neighbors is FRR's answer to show bgp vrf all neighbors json. It has an established unnumbered
// session of peer-fabric with BFD, and a session of peer-tor that is not established.
const neighbors = `{"default": {"vrfId": 0, "vrfName": "default",
  "eth1": {"bgpNeighborAddr": "fe80::1", "peerGroup": "peer-fabric", "bgpState": "Established", "bgpTimerUpMsec": 3723000,
    "addressFamilyInfo": {"ipv6Unicast": {"acceptedPrefixCounter": 1, "sentPrefixCounter": 2}},
    "peerBfdInfo": {"status": "Up"}},
  "192.0.2.1": {"peerGroup": "peer-tor", "bgpState": "Active", "addressFamilyInfo": {}}}}`

// TestBGPBlock proves that the status shows the BGP sessions, and a problem when one is not
// established or FRR does not answer. It shows nothing on a node without a speaker or an image
// without FRR.
func TestBGPBlock(t *testing.T) {
	speaker := filepath.Join(t.TempDir(), "speaker")
	if err := os.WriteFile(speaker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h := New(Options{Vtysh: "vtysh", Speaker: speaker, Run: &tooltest.Runner{Rules: []tooltest.Rule{{Prefix: "vtysh", Out: neighbors}}}})
	b, ok := h.bgpBlock(context.Background())
	want := display.Block{Line: "bgp:", Problem: true, Table: &display.Table{
		Columns: []string{"PEER", "NEIGHBOR", "STATE", "UP", "RECEIVED", "SENT", "BFD"},
		Rows: [][]string{
			{"fabric", "eth1", "Established", "1h2m3s", "1", "2", "up"},
			{"tor", "192.0.2.1", "Active", "-", "0", "0", "-"},
		},
	}}
	if !ok || !reflect.DeepEqual(b, want) {
		t.Errorf("bgp block:\n%+v\nwant\n%+v", b, want)
	}

	h = New(Options{Vtysh: "vtysh", Speaker: speaker, Run: &tooltest.Runner{Rules: []tooltest.Rule{{Prefix: "vtysh", Err: errors.New("exec: vtysh failed")}}}})
	if b, ok := h.bgpBlock(context.Background()); !ok || !b.Problem || b.Line != "bgp: unknown: exec: vtysh failed" {
		t.Errorf("bgp block of an FRR that does not answer: %+v", b)
	}
	if _, ok := New(Options{Vtysh: "vtysh", Speaker: filepath.Join(t.TempDir(), "none")}).bgpBlock(context.Background()); ok {
		t.Error("a node without a speaker shows a bgp block")
	}
	if _, ok := New(Options{}).bgpBlock(context.Background()); ok {
		t.Error("an image without FRR shows a bgp block")
	}
}
