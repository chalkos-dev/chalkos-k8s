package hooks

import (
	"context"
	"net/http"

	"github.com/chalkos-dev/chalkos/pkg/hook"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// RevokeArgs are the arguments of the revoke hook: a revoked name, and whether it is retired. A
// name that is not retired only gets a cutoff.
type RevokeArgs struct {
	Node    string `json:"node"`
	Retired bool   `json:"retired"`
}

// revoke is the Kubernetes part of a revocation. It adds a retired name to the names the API
// server's admission policy refuses, and deletes its Node. A cutoff needs no change, because a node
// that is reinstalled under its name keeps the name.
func (h *Hooks) revoke(ctx context.Context, _ hook.Call, a RevokeArgs) hook.Result[agent.Retired] {
	if !a.Retired {
		return hook.OK(agent.Retired{}, "a cutoff needs nothing from Kubernetes")
	}
	var r agent.Retired
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodPost, "/retire", agent.RetireRequest{Node: a.Node}, &r); err != nil {
		return failed[agent.Retired](err)
	}
	msg := a.Node + " added to the admission-policy list"
	if !r.Added {
		msg = a.Node + " is in the admission-policy list already"
	}
	if r.NodeDeleted {
		msg += "; its Node deleted"
	}
	return hook.OK(r, "%s", msg)
}
