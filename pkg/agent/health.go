package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// Health checks the node's part in its cluster once the node has materials. On a worker, the
// kubelet must be healthy and the Node registered. On a bootstrapped control plane, the etcd member
// must answer, the API server must be ready and the kubelet healthy.
//
// decided is false for a node in no cluster, for a node without materials and for a control plane
// that is not an etcd member yet. The boot's other checks then decide. If decided is true, err says
// why the node is not healthy.
func (a *Agent) Health(ctx context.Context) (decided bool, err error) {
	k := a.k
	// A node in no cluster may still hold materials, so this comes first.
	c, clusterErr := k.cluster()
	if errors.Is(clusterErr, errNoCluster) {
		return false, nil
	}
	if _, err := k.state.ReadSecrets(); errors.Is(err, knode.ErrNoMaterials) {
		return false, nil
	}
	switch prep, err := readPreparation(k.state); {
	case err != nil:
		return true, err
	case prep.problem() != "":
		return true, errors.New(prep.problem())
	}
	if clusterErr != nil {
		return true, clusterErr
	}
	if c.Kind == k8s.KindWorker {
		if err := k.kubeletHealthy(ctx); err != nil {
			return true, err
		}
		if _, err := k.hooks.Node(ctx); err != nil {
			return true, fmt.Errorf("the Node is not registered: %w", err)
		}
		return true, nil
	}
	// A control plane that is not an etcd member yet waits for a bootstrap or for a cluster to
	// join.
	if m, _, err := k.state.ReadMembership(); err != nil {
		return true, err
	} else if m != knode.MembershipBootstrapped {
		return false, nil
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return true, err
	}
	if err := k.etcdHealthy(ctx, c, share); err != nil {
		return true, err
	}
	if !k.hooks.APIServerReady(ctx, c, share) {
		return true, errors.New("the API server is not ready")
	}
	return true, k.kubeletHealthy(ctx)
}

func (k *side) kubeletHealthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.o.Kubelet, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("the kubelet is not healthy: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the kubelet is not healthy: %s", resp.Status)
	}
	return nil
}

// etcdHealthy checks that the node's own etcd member answers.
func (k *side) etcdHealthy(ctx context.Context, c k8s.Cluster, share kpki.Secrets) error {
	cli, err := k.dialEtcd(c, share)
	if err != nil {
		return fmt.Errorf("etcd: %w", err)
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	own, _, err := cli.Local(ctx, k.localEtcd(c))
	if err != nil {
		return fmt.Errorf("the etcd member is not healthy: %w", err)
	}
	if err := cli.Health(ctx, []etcd.Member{own})[own.ID]; err != nil {
		return fmt.Errorf("the etcd member is not healthy: %w", err)
	}
	return nil
}
