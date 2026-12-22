package hooks

import (
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/hook/display"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// TestRevokeHook proves that the hook retires a name through the agent and reports what it did. A
// cutoff sends no request, and a refusal of the agent becomes DENIED.
func TestRevokeHook(t *testing.T) {
	var asked map[string]any
	socket := serveAgent(t, map[string]any{
		"POST /retire": func(body map[string]any) any {
			asked = body
			return agent.Retired{Added: true, NodeDeleted: true}
		},
	})
	if r := runWith(t, socket, "revoke", map[string]any{"node": "w1", "retired": true}); !ok(r) || r.GetMessage() != "w1 added to the admission-policy list; its Node deleted" || asked["node"] != "w1" {
		t.Errorf("revoke of a retired name: %v, asked %v", r, asked)
	}
	again := serveAgent(t, map[string]any{"POST /retire": agent.Retired{}})
	if r := runWith(t, again, "revoke", map[string]any{"node": "w1", "retired": true}); !ok(r) || r.GetMessage() != "w1 is in the admission-policy list already" {
		t.Errorf("revoke of a name listed already: %v", r)
	}
	none := serveAgent(t, map[string]any{})
	if r := runWith(t, none, "revoke", map[string]any{"node": "w1", "retired": false}); !ok(r) || r.GetMessage() != "a cutoff needs nothing from Kubernetes" {
		t.Errorf("revoke of a cutoff: %v", r)
	}
	full := serveAgent(t, map[string]any{"POST /retire": &agent.Refusal{Reason: agent.ReasonRevokedListFull, Message: "the list is full"}})
	if r := runWith(t, full, "revoke", map[string]any{"node": "w1", "retired": true}); !denied(r, agent.ReasonRevokedListFull) {
		t.Errorf("revoke the agent refuses: %v", r)
	}
}

// TestStatusRetiredNames proves that the status shows a control plane's retired names. It shows a
// problem if the list is more than four fifths full or cannot be read.
func TestStatusRetiredNames(t *testing.T) {
	base := agent.StatusAnswer{Status: agent.Status{Kind: "controlplane", Phase: agent.PhaseBootstrapped, State: "bootstrapped"}}
	last := func(s agent.StatusAnswer) display.Block {
		b := StatusBlocks(s).Blocks
		return b[len(b)-1]
	}
	s := base
	s.Retired = &agent.RetiredNames{Names: []string{"w1", "w7"}, Length: 10, Capacity: 100}
	if got := last(s); got != (display.Block{Line: "retired names: w1, w7"}) {
		t.Errorf("two retired names: %+v", got)
	}
	s.Retired.Length = 81
	if got := last(s); got != (display.Block{Line: "retired names: w1, w7; the list is 81% full", Problem: true}) {
		t.Errorf("a list past four fifths: %+v", got)
	}
	s.Retired, s.RetiredError = nil, "connection refused"
	if got := last(s); got != (display.Block{Line: "retired names: unknown: connection refused", Problem: true}) {
		t.Errorf("a list that could not be read: %+v", got)
	}
}
