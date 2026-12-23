package hooks

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// Timeouts of the rotation hooks that need more than one round of requests:
//   - restartTimeout: restarting the add-ons, which waits for kube-root-ca.crt and their rollouts,
//     or restarting the kubelet.
//   - reencryptTimeout: rewriting every encrypted object.
const (
	restartTimeout   = 10 * time.Minute
	reencryptTimeout = 30 * time.Minute
)

// Restarted is the answer of restart-addons.
type Restarted = agent.Restarted

// SwitchedArgs are the arguments of tokens-current: the time when every node had applied the
// rotation's switch.
type SwitchedArgs struct {
	Switched time.Time `json:"switched"`
}

// AcceptedArgs are the arguments of pods-trust-ca: the time when every node had applied the
// rotation's accept. It is zero if the rotation does not record it.
type AcceptedArgs struct {
	Accepted time.Time `json:"accepted,omitzero"`
}

// timeQuery returns the query that passes the time t to the agent as the parameter name.
func timeQuery(name string, t time.Time) string {
	return "?" + name + "=" + url.QueryEscape(t.UTC().Format(time.RFC3339Nano))
}

// listedAtMost is how many pods or Secrets a guard's message names at most.
const listedAtMost = 10

// TokenSecrets is the answer of token-secrets: the Secrets of type
// kubernetes.io/service-account-token, as namespace/name.
type TokenSecrets struct {
	Secrets []string `json:"secrets"`
}

// renewKubeletServing makes the node's kubelet request a new serving certificate from the current
// kubelet serving CA. A rotation of the cluster's CAs needs this.
func (h *Hooks) renewKubeletServing(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[hook.None] {
	if err := askWithin(ctx, restartTimeout, h.o.Socket, http.MethodPost, "/renew-kubelet-serving", nil, &struct{}{}); err != nil {
		return failed[hook.None](err)
	}
	return hook.OK(hook.None{}, "the kubelet requests a new serving certificate")
}

// restartAddons restarts the workloads of the cluster's add-ons, so that their pods read the
// current CAs and service-account tokens.
func (h *Hooks) restartAddons(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[Restarted] {
	var r Restarted
	if err := askWithin(ctx, restartTimeout, h.o.Socket, http.MethodPost, "/restart-addons", nil, &r); err != nil {
		return failed[Restarted](err)
	}
	msg := "restarted " + strs.Count(len(r.Restarted), "workload")
	if len(r.NotWaited) > 0 {
		msg += "; not waited for, as they update their pods only when deleted: " + strings.Join(r.NotWaited, ", ")
	}
	return hook.OK(r, "%s", msg)
}

// tokenSecrets lists the Secrets with service-account tokens. Nothing signs these tokens again
// after a rotation of the service-account key.
func (h *Hooks) tokenSecrets(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[TokenSecrets] {
	var names []string
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodGet, "/token-secrets", nil, &names); err != nil {
		return failed[TokenSecrets](err)
	}
	return hook.OK(TokenSecrets{Secrets: names}, "%s", strs.Count(len(names), "token Secret"))
}

// reencryptSecrets rewrites the encrypted objects, so that the API server encrypts them with the
// current key.
func (h *Hooks) reencryptSecrets(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[agent.Reencrypted] {
	var r agent.Reencrypted
	if err := askWithin(ctx, reencryptTimeout, h.o.Socket, http.MethodPost, "/reencrypt", nil, &r); err != nil {
		return failed[agent.Reencrypted](err)
	}
	if old := r.Encrypted.Old(); old > 0 {
		return hook.Retry[agent.Reencrypted](agentRetry, "rewrote %s; etcd still holds %s encrypted with another key than %s", strs.Count(r.Rewritten, "object"), strs.Count(old, "object"), r.Encrypted.Current)
	}
	return hook.OK(r, "rewrote %s, every one encrypted with %s", strs.Count(r.Rewritten, "object"), r.Encrypted.Current)
}

// encryptedCurrent checks that etcd has no object encrypted with another key than the current one.
// The finish of a rotation needs this before it removes the old key.
func (h *Hooks) encryptedCurrent(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[agent.Encrypted] {
	var e agent.Encrypted
	if err := askWithin(ctx, etcdStateTimeout, h.o.Socket, http.MethodGet, "/encrypted", nil, &e); err != nil {
		return failed[agent.Encrypted](err)
	}
	if old := e.Old(); old > 0 {
		return hook.Retry[agent.Encrypted](agentRetry, "etcd holds %s encrypted with another key than %s, which removing the old key would lose", strs.Count(old, "object"), e.Current)
	}
	return hook.OK(e, "every encrypted object uses %s", e.Current)
}

// podsTrustCA checks that no running pod started before every node had accepted the new Kubernetes
// CA. Such a pod may trust only the old CA and would then lose the API server at the finish unless it
// is restarted.
func (h *Hooks) podsTrustCA(ctx context.Context, _ hook.Call, a AcceptedArgs) hook.Result[agent.PodsTrustCA] {
	var p agent.PodsTrustCA
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodGet, "/pods-trust-ca"+timeQuery("accepted", a.Accepted), nil, &p); err != nil {
		return failed[agent.PodsTrustCA](err)
	}
	if len(p.Pods) > 0 {
		return hook.Denied[agent.PodsTrustCA](ReasonNeedsRestart, "restart the pods that started before every node accepted the new Kubernetes CA; they may trust the old one alone and lose the API server at the finish (%s): %s",
			strs.Count(len(p.Pods), "pod"), listed(p.Pods))
	}
	return hook.OK(p, "every running pod trusts the new Kubernetes CA")
}

// tokensCurrent checks that no pod has a projected service-account token signed by the old key, and
// that no Secret of type kubernetes.io/service-account-token contains one.
func (h *Hooks) tokensCurrent(ctx context.Context, _ hook.Call, a SwitchedArgs) hook.Result[agent.Tokens] {
	var t agent.Tokens
	if err := askWithin(ctx, apiTimeout, h.o.Socket, http.MethodGet, "/tokens"+timeQuery("switched", a.Switched), nil, &t); err != nil {
		return failed[agent.Tokens](err)
	}
	switch {
	case len(t.Secrets) > 0:
		return hook.Denied[agent.Tokens](ReasonRecreate, "delete and recreate the Secrets of type kubernetes.io/service-account-token that hold tokens of the old key, which nothing signs again (%s): %s",
			strs.Count(len(t.Secrets), "Secret"), listed(t.Secrets))
	case len(t.Pods) > 0:
		return hook.Retry[agent.Tokens](time.Until(t.RenewedBy), "%s may hold projected tokens of the old key until %s, when their kubelets renew them",
			strs.Count(len(t.Pods), "pod"), t.RenewedBy.UTC().Format(time.RFC3339))
	}
	return hook.OK(t, "every pod's token and every token Secret is of the new key")
}

// listed returns the first listedAtMost names and says how many more there are.
func listed(names []string) string {
	if len(names) <= listedAtMost {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:listedAtMost], ", ") + fmt.Sprintf(" and %d more", len(names)-listedAtMost)
}
