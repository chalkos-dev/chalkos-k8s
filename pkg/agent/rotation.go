package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// Restarted are the workloads RestartAddons restarted, as namespace/kind/name, and those of them
// it did not wait for, which update their pods only when they are deleted.
type Restarted struct {
	Restarted []string `json:"restarted"`
	NotWaited []string `json:"notWaited"`
}

// RestartAddons restarts the workloads of the cluster's add-ons once kube-root-ca.crt holds the
// control plane's CAs in their namespaces, as a pod reads its service account's CAs and tokens at
// start, and waits for their rollouts. The add-ons are those every control plane applied, its
// Addon documents' included. The node must be a control plane that is an etcd member.
func (a *Agent) RestartAddons(ctx context.Context) (Restarted, error) {
	k := a.k
	client, cp, err := k.apiClient(k.etcdMember)
	if err != nil {
		return Restarted{}, err
	}
	rollout := addonRollout{apps: client.AppsV1(), configMaps: client.CoreV1(), interval: k.timing.Poll, now: time.Now}
	restarted, notWaited, err := rollout.restart(ctx, cp.share.CABundle())
	return Restarted{Restarted: orEmpty(restarted), NotWaited: orEmpty(notWaited)}, err
}

// TokenSecrets lists the cluster's Secrets of type kubernetes.io/service-account-token, as
// namespace/name, which hold tokens nothing signs again after a rotation of the service-account
// key.
func (a *Agent) TokenSecrets(ctx context.Context) ([]string, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return nil, err
	}
	names, err := tokenSecrets(ctx, client.CoreV1(), nil)
	return orEmpty(names), err
}

// PodsTrustCA are the running pods, as namespace/name, that read their service account's CAs,
// kube-root-ca.crt, before a rotation of the Kubernetes CAs began: they trust the old Kubernetes
// CA alone and lose the API server at the finish, unless restarted.
type PodsTrustCA struct {
	Pods []string `json:"pods"`
}

// PodsTrustCA lists the cluster's running pods that mount kube-root-ca.crt and started before the
// Kubernetes CA that issues was made: after a rotation's switch, before the rotation began. A pod
// that started since reads the new CA beside the old one, as the add-ons restarted in the accept
// phase do.
func (a *Agent) PodsTrustCA(ctx context.Context) (PodsTrustCA, error) {
	client, cp, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return PodsTrustCA{}, err
	}
	ca, _, err := cp.share.CA.Parse()
	if err != nil {
		return PodsTrustCA{}, fmt.Errorf("the Kubernetes CA: %w", err)
	}
	return podsTrustCA(ctx, client.CoreV1(), pki.IssuedAt(ca))
}

// Tokens are the service-account tokens of the old key after a rotation's switch: the running
// pods, as namespace/name, whose projected tokens their kubelets may not have renewed yet, and
// RenewedBy, when the last of them is renewed; and the Secrets of type
// kubernetes.io/service-account-token created before the switch, which nothing signs again.
type Tokens struct {
	Pods      []string  `json:"pods"`
	RenewedBy time.Time `json:"renewedBy,omitzero"`
	Secrets   []string  `json:"secrets"`
}

// Tokens finds the tokens of the old service-account key at now, after the switch at switched. A
// kubelet renews a projected token once it is older than 80% of its expirationSeconds or than 24
// hours, so a pod that started before the switch holds a token of the new key at the latest that
// long after the switch.
func (a *Agent) Tokens(ctx context.Context, switched, now time.Time) (Tokens, error) {
	client, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return Tokens{}, err
	}
	return observeTokens(ctx, client.CoreV1(), switched, now)
}

// Encrypted is how many objects of the encrypted resources etcd holds under each key name, and
// the name of the key the control plane encrypts with now.
type Encrypted struct {
	ByKey   map[string]uint64 `json:"byKey"`
	Current string            `json:"current"`
}

// Old is how many objects etcd holds under another key than the current one.
func (e Encrypted) Old() uint64 {
	var n uint64
	for key, count := range e.ByKey {
		if key != e.Current {
			n += count
		}
	}
	return n
}

// Encrypted counts the objects of the encrypted resources the node's etcd member holds by the
// name of the key each is encrypted with. The node must be an etcd member.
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

// Reencrypt rewrites the objects of the encrypted resources, which the API server writes with the
// key it encrypts with now, and counts them by key again.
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

// RenewKubeletServing removes the kubelet's serving certificates and restarts the kubelet, which
// requests a new one, issued by the kubelet serving CA that issues now.
func (a *Agent) RenewKubeletServing(ctx context.Context) error {
	k := a.k
	return renewKubeletServing(ctx, k.state.KubeletPKI, k.hooks.RestartKubelet)
}
