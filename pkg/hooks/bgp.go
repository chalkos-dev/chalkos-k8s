package hooks

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"time"

	"github.com/chalkos-dev/chalkos-router/pkg/frr/status"
	"github.com/chalkos-dev/chalkos/pkg/hook/display"
)

// bgpBlock returns the BGP block of the node's status: its sessions, and a problem if one is not
// established or FRR does not answer. ok is false if the image has no FRR or the node's config has
// no BGPSpeaker, since FRR does not run then.
func (h *Hooks) bgpBlock(ctx context.Context) (b display.Block, ok bool) {
	if h.o.Vtysh == "" {
		return display.Block{}, false
	}
	if _, err := os.Stat(h.o.Speaker); errors.Is(err, fs.ErrNotExist) {
		return display.Block{}, false
	}
	peers, err := status.ReadPeers(ctx, h.o.Run, h.o.Vtysh)
	if err != nil {
		return display.Block{Line: "bgp: unknown: " + err.Error(), Problem: true}, true
	}
	if len(peers) == 0 {
		return display.Block{Line: "bgp: no sessions"}, true
	}
	t := &display.Table{Columns: []string{"PEER", "NEIGHBOR", "STATE", "UP", "RECEIVED", "SENT", "BFD"}}
	established := 0
	for _, p := range peers {
		up := "-"
		if p.State == "Established" {
			established++
			up = (time.Duration(p.UptimeSeconds) * time.Second).String()
		}
		t.Rows = append(t.Rows, []string{p.Name, p.Neighbor, p.State, up,
			strconv.FormatUint(uint64(p.PrefixesReceived), 10), strconv.FormatUint(uint64(p.PrefixesSent), 10), cmp.Or(p.BFD, "-")})
	}
	return display.Block{Line: "bgp:", Table: t, Problem: established < len(peers)}, true
}
