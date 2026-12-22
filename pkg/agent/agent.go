// Package agent is the k8s flavor's node agent, which runs as chalkos-k8s agent. On a control plane
// it applies chalkos's add-ons and the Addon documents, approves the kubelets' serving certificates
// and renews the control plane's certificates. Until a control-plane node is an etcd member, the
// agent joins it to the cluster. The VIP election runs in a separate process, chalkos-k8s vip.
package agent

import (
	"context"
	"errors"
	"log"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// Agent is the node's Kubernetes side, as the flavor's service runs it.
type Agent struct{ k *side }

// New returns the agent of the node with the options o.
func New(o Options) *Agent { return &Agent{k: newSide(o)} }

// Run runs the agent's loops until ctx ends. A bootstrapped control plane runs the control plane's
// loop. One that is neither bootstrapped nor left etcd runs the join. A worker runs none. ready is
// called once the loops started. Each value of reload restarts the control plane's loop, which then
// reads the node's current materials and documents.
func (a *Agent) Run(ctx context.Context, reload <-chan struct{}, ready func()) error {
	a.k.startLoops()
	if ready != nil {
		ready()
	}
	for {
		select {
		case <-ctx.Done():
			a.k.stop()
			return nil
		case <-reload:
			a.k.reloadControlPlane()
		}
	}
}

// RunVIP takes part in the cluster's VIP election until ctx ends and releases the VIPs before it
// returns. On a worker, or in a cluster without VIPs, it only waits for ctx. ready is called once
// it started.
func (a *Agent) RunVIP(ctx context.Context, ready func()) error {
	c, err := a.k.cluster()
	switch {
	case errors.Is(err, errNoCluster):
		log.Print("kubernetes: the node is in no cluster; it takes no part in the VIP election")
	case err != nil:
		return err
	}
	if ready != nil {
		ready()
	}
	if err != nil || c.Kind != k8s.KindControlPlane || len(c.VIP.Addresses) == 0 {
		<-ctx.Done()
		return nil
	}
	a.k.superviseVIP(ctx)
	return nil
}

// Status returns the node's Kubernetes side as the agent sees it now.
func (a *Agent) Status(ctx context.Context) (*Status, error) { return a.k.status(ctx) }
