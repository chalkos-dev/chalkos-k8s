package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// Restarted is the result of RestartAddons: the workloads it restarted, as namespace/kind/name, and
// those it did not wait for, because they update their pods only when these are deleted. Workloads
// whose restart an earlier call began are among the restarted ones.
type Restarted struct {
	Restarted []string `json:"restarted"`
	NotWaited []string `json:"notWaited"`
}

// RestartAddons restarts the workloads of the cluster's add-ons and waits for their rollouts. A pod
// reads its service account's CAs and tokens at start, so it first waits until kube-root-ca.crt in
// the add-ons' namespaces has the control plane's CAs. The add-ons are those that any control plane
// applied, including Addon documents. It fails while a pod from before an interrupted restart runs
// that no add-on replaces any more. The node must be a control plane that is an etcd member.
func (a *Agent) RestartAddons(ctx context.Context) (Restarted, error) {
	k := a.k
	client, cp, err := k.apiClient(k.etcdMember)
	if err != nil {
		return Restarted{}, err
	}
	rollout := addonRollout{apps: client.AppsV1(), core: client.CoreV1(), interval: k.timing.Poll, now: time.Now}
	restarted, notWaited, err := rollout.restart(ctx, cp.share.CABundle())
	return Restarted{Restarted: orEmpty(restarted), NotWaited: orEmpty(notWaited)}, err
}

// AddonsToRestart lists the workloads of the cluster's add-ons, as namespace/kind/name, that
// RestartAddons has not restarted with the control plane's current Kubernetes CAs. It also lists
// the pods that a restart still has to replace, as namespace/Pod/name.
func (a *Agent) AddonsToRestart(ctx context.Context) ([]string, error) {
	client, cp, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return nil, err
	}
	names, err := notRestarted(ctx, client.AppsV1(), cp.share.CABundle())
	if err != nil {
		return nil, err
	}
	pods, err := podsToReplace(ctx, client.CoreV1())
	if err != nil {
		return nil, err
	}
	for _, p := range pods {
		names = append(names, p.Namespace+"/Pod/"+p.Name)
	}
	return orEmpty(names), nil
}

// TokenSecrets lists the cluster's Secrets of type kubernetes.io/service-account-token, as
// namespace/name. After a rotation of the service-account key, nothing signs their tokens again.
func (a *Agent) TokenSecrets(ctx context.Context) ([]string, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return nil, err
	}
	names, err := tokenSecrets(ctx, client.CoreV1(), nil)
	return orEmpty(names), err
}

// PodsTrustCA are the running pods, as namespace/name, that read their service account's CAs
// (kube-root-ca.crt) before a rotation of the Kubernetes CAs had put the new CA there. They trust
// only the old Kubernetes CA and lose the API server when the rotation finishes, unless they are
// restarted.
type PodsTrustCA struct {
	Pods []string `json:"pods"`
}

// PodsTrustCA lists the cluster's running pods that mount kube-root-ca.crt and started before
// accepted, the time when every node had applied the accept phase of the rotation. By then,
// kube-root-ca.crt has both the old and the new CA. The add-ons restart again in the switch phase, so
// they are not in the list.
//
// accepted is zero for a rotation that began with a chalkos version that does not record it. The list
// then has the pods that started before the issuing Kubernetes CA was made.
func (a *Agent) PodsTrustCA(ctx context.Context, accepted time.Time) (PodsTrustCA, error) {
	client, cp, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return PodsTrustCA{}, err
	}
	ca, _, err := cp.share.CA.Parse()
	if err != nil {
		return PodsTrustCA{}, fmt.Errorf("the Kubernetes CA: %w", err)
	}
	since := pki.IssuedAt(ca)
	if accepted.After(since) {
		since = accepted
	}
	return podsTrustCA(ctx, client.CoreV1(), since)
}

// Tokens are the service-account tokens that may still be signed by the old key after a rotation's
// switch. They are the running pods, as namespace/name, whose kubelets may not have renewed the
// projected tokens yet, and the Secrets of type kubernetes.io/service-account-token created before
// the switch, which nothing signs again. RenewedBy is when the last of the pods' tokens is renewed.
type Tokens struct {
	Pods      []string  `json:"pods"`
	RenewedBy time.Time `json:"renewedBy,omitzero"`
	Secrets   []string  `json:"secrets"`
}

// Tokens finds the tokens of the old service-account key at the time now, after the switch at the
// time switched. A kubelet renews a projected token once it is older than 80% of its
// expirationSeconds or than 24 hours. A pod from before the switch therefore has a token of the new
// key at most that long after the switch.
func (a *Agent) Tokens(ctx context.Context, switched, now time.Time) (Tokens, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return Tokens{}, err
	}
	return observeTokens(ctx, client.CoreV1(), switched, now)
}

// Encrypted is how many objects of the encrypted resources etcd holds under each key name, and the
// name of the key that the control plane currently encrypts with.
type Encrypted struct {
	ByKey   map[string]uint64 `json:"byKey"`
	Current string            `json:"current"`
}

// Old returns how many objects etcd holds under a key other than the current one.
func (e Encrypted) Old() uint64 {
	var n uint64
	for key, count := range e.ByKey {
		if key != e.Current {
			n += count
		}
	}
	return n
}

// Encrypted counts the objects of the encrypted resources in the node's etcd member by the name of
// their key. The node must be an etcd member.
func (a *Agent) Encrypted(ctx context.Context) (Encrypted, error) {
	k := a.k
	cp, err := k.etcdMember()
	if err != nil {
		return Encrypted{}, err
	}
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return Encrypted{Current: cp.share.EncryptionKeyName}, err
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	byKey, err := countEncrypted(ctx, cli)
	return Encrypted{ByKey: byKey, Current: cp.share.EncryptionKeyName}, err
}

// Reencrypt rewrites the objects of the encrypted resources, so that the API server encrypts them
// with its current key. It then counts them by key again.
func (a *Agent) Reencrypt(ctx context.Context) (uint64, Encrypted, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return 0, Encrypted{}, err
	}
	rewritten, err := rewriteEncrypted(ctx, client.CoreV1())
	if err != nil {
		return rewritten, Encrypted{}, err
	}
	e, err := a.Encrypted(ctx)
	return rewritten, e, err
}

// RenewKubeletServing removes the kubelet's serving certificates and restarts the kubelet. It then
// requests a new certificate from the current kubelet serving CA.
func (a *Agent) RenewKubeletServing(ctx context.Context) error {
	k := a.k
	return renewKubeletServing(ctx, k.state.KubeletPKI, k.hooks.RestartKubelet)
}
