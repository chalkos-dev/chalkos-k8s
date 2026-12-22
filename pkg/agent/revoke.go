package agent

import (
	"context"
	"fmt"
	"log"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapply "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/apply"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/revoked"
)

// ReasonRevokedListFull: the admission policy's list of retired names has no room for another.
const ReasonRevokedListFull = "REVOKED_LIST_FULL"

// Retired is the result of Retire: whether it added the name to the list, which may already have
// it, and whether it deleted the name's Node.
type Retired struct {
	Added       bool `json:"added"`
	NodeDeleted bool `json:"nodeDeleted"`
}

// Retire is the Kubernetes part of retiring a name. It adds the name to the list that the API
// server's admission policy refuses, applies the policy and deletes the name's Node. The name is
// never issued again, so its kubelet is shut out for good.
//
// For a name that is already listed, it applies the policy and deletes the Node again, so a
// repeated call repairs one that failed half way. The node must be a control plane that is an etcd
// member, because its API server keeps the list.
func (a *Agent) Retire(ctx context.Context, name string) (Retired, error) {
	if err := checkNodeName(name); err != nil {
		return Retired{}, err
	}
	cs, _, err := a.k.apiClient(a.k.etcdMember)
	if err != nil {
		return Retired{}, err
	}
	// Check the limit before adding the name. The API server does not compile a policy whose list
	// is too long, and retired names are never dropped.
	full := func(l revoked.List) error {
		if n := revoked.LiteralLength(l); n > revoked.MaxLiteralLength {
			return refuse(ReasonRevokedListFull, "retiring %s would make the admission policy's list of the %d retired names %d characters long, past the %d chalkos-k8s allows below the API server's limit on an expression",
				name, len(l), n, revoked.MaxLiteralLength)
		}
		return nil
	}
	var r Retired
	if r.Added, err = revoked.Add(ctx, cs, name, full); err != nil {
		return Retired{}, err
	}
	if err := kapply.EnforceRevoked(ctx, cs); err != nil {
		return Retired{}, fmt.Errorf("%s is listed, but the API server's admission policy was not updated: %w", name, err)
	}
	switch err := cs.CoreV1().Nodes().Delete(ctx, name, metav1.DeleteOptions{}); {
	case apierrors.IsNotFound(err):
	case err != nil:
		return Retired{}, fmt.Errorf("%s is listed, but deleting its Node failed: %w", name, err)
	default:
		r.NodeDeleted = true
	}
	log.Printf("kubernetes: retired the node name %s (added %v, Node deleted %v)", name, r.Added, r.NodeDeleted)
	return r, nil
}

// RetiredNames are the names that a bootstrapped control plane's admission policy refuses, with the
// length of their list and its limit in code points.
type RetiredNames struct {
	Names    []string `json:"names"`
	Length   int      `json:"length"`
	Capacity int      `json:"capacity"`
}

// retiredNames reads the retired names through the node's own API server.
func (k *side) retiredNames(ctx context.Context) (RetiredNames, error) {
	cs, _, err := k.apiClient(k.etcdMember)
	if err != nil {
		return RetiredNames{}, err
	}
	l, err := revoked.Load(ctx, cs)
	if err != nil {
		return RetiredNames{}, err
	}
	names := []string(l)
	if names == nil {
		names = []string{}
	}
	return RetiredNames{Names: names, Length: revoked.LiteralLength(l), Capacity: revoked.MaxLiteralLength}, nil
}
