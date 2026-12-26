package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
)

// ErrBootstrappedAlready refuses to bootstrap a node that is already an etcd member, because it was
// bootstrapped or joined the cluster.
var ErrBootstrappedAlready = errors.New("the node is bootstrapped already")

// Bootstrap initialises the cluster's etcd on the node, which must be a control plane, and starts
// its control plane. It then waits until chalkos's add-ons and the Addon documents are applied and
// returns how many objects that was. If the node is already an etcd member, the error wraps
// ErrBootstrappedAlready. Before that, it finishes a bootstrap that failed after its marker.
func (a *Agent) Bootstrap(ctx context.Context) (applied int, err error) {
	k := a.k
	c, err := k.cluster()
	if err != nil {
		return 0, err
	}
	if c.Kind != k8s.KindControlPlane {
		return 0, errors.New("the node is a worker; bootstrap a control-plane node")
	}
	done, err := k.bootstrap(ctx, c)
	if err != nil {
		return 0, err
	}
	select {
	case <-done:
	case <-ctx.Done():
		return 0, fmt.Errorf("etcd is initialised and the control plane starts, but chalkos's add-ons and the objects of the Addon documents were not applied yet; chalkctl status shows its progress: %w", ctx.Err())
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.count, nil
}

// bootstrap commits the node to initialising etcd. It writes the marker first. If a later step
// fails, the next bootstrap, start of the agent or boot retries it and never initialises a second
// cluster.
func (k *side) bootstrap(ctx context.Context, c k8s.Cluster) (chan struct{}, error) {
	m, leftovers, err := k.state.ReadMembership()
	if err != nil {
		return nil, err
	}
	switch {
	case m == knode.MembershipBootstrapped:
		if err := k.resumeBootstrap(); err != nil {
			return nil, err
		}
		return nil, ErrBootstrappedAlready
	case m == knode.MembershipLeft:
		return nil, fmt.Errorf("the node left etcd; reinstall it to join the cluster again")
	case leftovers.EtcdData:
		return nil, fmt.Errorf("%s holds etcd data; reset VAR before bootstrapping a new cluster on this node", k.state.EtcdData)
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	// The static pods advertise the node's address and read the certificates that the preparation
	// writes. It runs at boot and may not have finished, although chalkd already answers.
	switch prep, err := readPreparation(k.state); {
	case err != nil:
		return nil, err
	case prep.failure != "":
		return nil, fmt.Errorf("%s", prep.problem())
	case !prep.done:
		return nil, fmt.Errorf("%w; see the journal of k8s-prepare.service", knode.ErrNotPrepared)
	}
	ips, err := k.state.ReadNodeIPs()
	if err != nil {
		return nil, err
	}
	if !k.membership.TryLock() {
		return nil, fmt.Errorf("the node is joining the cluster at %s; chalkctl status shows its progress", c.Endpoint)
	}
	defer k.membership.Unlock()
	// A join may have run while the node waited for the lock.
	if m, leftovers, err = k.state.ReadMembership(); err != nil {
		return nil, err
	}
	switch {
	case m == knode.MembershipBootstrapped:
		return nil, fmt.Errorf("%w: it joined the cluster", ErrBootstrappedAlready)
	case m == knode.MembershipLeft:
		return nil, fmt.Errorf("the node left etcd; reinstall it to join the cluster again")
	case m == knode.MembershipJoining:
		// The node may already be an etcd member of the cluster without having learned so.
		return nil, fmt.Errorf("the node started joining the cluster at %s; finish the join or remove its member and reinstall", c.Endpoint)
	case leftovers.InitialCluster:
		return nil, fmt.Errorf("the node is joining the cluster at %s; chalkctl status shows its progress", c.Endpoint)
	}
	// A second bootstrap would start a second cluster.
	answers, err := k.hooks.ClusterAnswers(ctx, c, share)
	if _, ok := errors.AsType[foreignCAError](err); ok {
		return nil, fmt.Errorf("%v; a bootstrap would start a second cluster behind the endpoint: check that the node was installed from the cluster's secrets file", err)
	}
	if err != nil {
		return nil, fmt.Errorf("check for an API server at %s before bootstrapping: %w", c.Endpoint, err)
	}
	if answers {
		return nil, fmt.Errorf("the cluster's API server answers at %s; this node joins it on its own", c.Endpoint)
	}
	// From now on, etcd's peers and the certificates identify the node by its addresses.
	if err := k.state.WritePin(ips); err != nil {
		return nil, err
	}
	if err := k.state.MarkBootstrapped(time.Now()); err != nil {
		return nil, fmt.Errorf("record the bootstrap: %w", err)
	}
	if err := k.state.RenderStaticPods(); err != nil {
		return nil, fmt.Errorf("render the static pods: %w", err)
	}
	log.Print("bootstrapped: the control plane starts")
	return k.start(), nil
}

// resumeBootstrap finishes a bootstrap that failed after it wrote its marker. It renders the static
// pods if one is missing or outdated, and starts the loops unless they run. If it cannot get the
// membership lock, it does nothing: a leave holds the lock while it stops the control plane.
func (k *side) resumeBootstrap() error {
	if !k.membership.TryLock() {
		return nil
	}
	defer k.membership.Unlock()
	if err := k.state.RefreshStaticPods(); err != nil {
		return fmt.Errorf("render the static pods: %w", err)
	}
	k.startLoops()
	return nil
}
