package agent

import (
	"context"
	"crypto/x509"
	"fmt"
	"log"
	"net/url"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
)

// rebootRestartTTL bounds etcd's restart reservation for a rollout's reboot. Before the drain of a
// control plane whose etcd member is a voter or learner, the rollout reserves the restart in the
// node's name, as a renewal does before it restarts the member. The reservation is released once
// the node is back with a healthy voter. Meanwhile the other control planes hold back their
// renewals and reboots.
//
// The limit matters for a node that never comes back. It covers the longest drain, MaxDrainTimeout,
// and twenty minutes for the rest: a minute or two to hand off etcd's leadership and release the
// VIPs, then the shutdown, the firmware and the boot of a real machine, until etcd has caught up
// and the Node is Ready.
const rebootRestartTTL = MaxDrainTimeout + 20*time.Minute

// RestartArgs has the name of the node whose etcd member a reboot or a delivery restarts.
type RestartArgs struct {
	Node string `json:"node"`
}

// RestartReserved is the result of ReserveRestart: whether the node holds the reservation and for
// how long, or why it needs none.
type RestartReserved struct {
	Reserved bool   `json:"reserved"`
	TTL      string `json:"ttl,omitempty"`
	Message  string `json:"message"`
}

// ReserveRestart reserves the restart of node's etcd member for its reboot, or for a delivery that
// may restart it, for rebootRestartTTL. A node that is no etcd member, or belongs to a cluster of
// fewer than three voters, needs no reservation. It fails while another node holds the reservation
// or etcd would lose its quorum, and the rollout's action retries.
func (a *Agent) ReserveRestart(ctx context.Context, node string) (RestartReserved, error) {
	k := a.k
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	cli, members, unhealthy, _, err := k.etcdState(ctx)
	if err != nil {
		return RestartReserved{}, err
	}
	defer cli.Close()
	if _, ok := memberNamed(members, node); !ok {
		return RestartReserved{Message: fmt.Sprintf("%s is no etcd member", node)}, nil
	}
	if _, err := reserveEtcdRestart(ctx, cli, members, unhealthy, node, rebootRestartTTL, ""); err != nil {
		return RestartReserved{}, err
	}
	if holder, err := cli.Reserved(ctx, etcdRestartKey); err != nil || holder != node {
		// A cluster with fewer than three voters uses no reservation.
		return RestartReserved{Message: fmt.Sprintf("etcd has fewer than three voters; %s needs no restart reservation", node)}, err
	}
	log.Printf("kubernetes: %s reserved the restart of its etcd member", node)
	return RestartReserved{Reserved: true, TTL: rebootRestartTTL.String(), Message: fmt.Sprintf("%s holds etcd's restart reservation for %s at most", node, rebootRestartTTL)}, nil
}

// RestartReleased is the result of ReleaseRestart: whether it deleted node's reservation.
type RestartReleased struct {
	Released bool `json:"released"`
}

// ReleaseRestart deletes etcd's restart reservation if node holds it. A reservation of another node
// stays. It fails, and the rollout's action retries, until two conditions are met:
// - node's etcd member, if it has one, is a healthy voter again
// - there is no etcdRestartMark, with which a renewal of node's certificates announces a restart
//
// The renewal's watcher deletes the mark once the member restarted on the renewed certificate.
// Otherwise the mark's lease ends it within etcdRestartTTL.
func (a *Agent) ReleaseRestart(ctx context.Context, node string) (bool, error) {
	k := a.k
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	cli, members, unhealthy, _, err := k.etcdState(ctx)
	if err != nil {
		return false, err
	}
	defer cli.Close()
	if m, ok := memberNamed(members, node); ok {
		switch {
		case m.Learner:
			return false, fmt.Errorf("waiting for %s's etcd member to be a voter again", node)
		case unhealthy[m.ID] != nil:
			return false, fmt.Errorf("waiting for %s's etcd member to be healthy again: %w", node, unhealthy[m.ID])
		}
	}
	released, err := cli.Release(ctx, etcdRestartKey, node, etcdRestartMark)
	if err != nil || released {
		if released {
			log.Printf("kubernetes: %s released etcd's restart reservation", node)
		}
		return released, err
	}
	switch holder, err := cli.Reserved(ctx, etcdRestartKey); {
	case err != nil:
		return false, err
	case holder != node:
		return false, nil
	}
	return false, fmt.Errorf("waiting for the renewal of %s's certificates to restart its etcd member, for %s at most", node, etcdRestartTTL)
}

// renewalRestart is an etcd restart that a renewal of the control plane's certificates reserved.
// lease is the lease of its mark, and also of the reservation unless the node already held a longer
// one. cert is the certificate that the etcd member serves after the restart.
type renewalRestart struct {
	lease int64
	cert  *x509.Certificate
}

// releaseRenewal releases the restart reservation of the last renewal once the restart is over. The
// node's etcd member must then serve the certificate the renewal wrote and be a healthy voter.
//
// It deletes the renewal's mark, and also the reservation if that is still on the renewal's lease.
// If a reboot took the reservation in the node's name, it moved it to a longer lease, and the
// reservation stays until etcd-restart-release. When the release is not possible yet or etcd does
// not answer, the next tick tries again. At the latest, the lease ends the reservation.
func (k *side) releaseRenewal(ctx context.Context) {
	k.mu.Lock()
	r := k.renewal
	k.mu.Unlock()
	if r.lease == 0 {
		return
	}
	if err := k.renewalRestarted(ctx, r); err != nil {
		log.Printf("kubernetes: the restart reservation of the renewal stays: %v", err)
		return
	}
	k.mu.Lock()
	if k.renewal.lease == r.lease {
		k.renewal = renewalRestart{}
	}
	k.mu.Unlock()
}

// renewalRestarted releases the renewal's reservation once the node's member has restarted on the
// renewed certificate and is a healthy voter. Until then it returns an error.
func (k *side) renewalRestarted(ctx context.Context, r renewalRestart) error {
	cp, err := k.etcdMember()
	if err != nil {
		return err
	}
	local, err := url.Parse(k.localEtcd(cp.cluster))
	if err != nil {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = servesCertificate(sctx, local.Host, r.cert)
	cancel()
	if err != nil {
		return fmt.Errorf("etcd %w", err)
	}
	ctx, cancel = k.etcdRequest(ctx)
	defer cancel()
	cli, members, unhealthy, _, err := k.etcdState(ctx)
	if err != nil {
		return err
	}
	defer cli.Close()
	m, ok := memberNamed(members, cp.name)
	switch {
	case !ok:
		return fmt.Errorf("etcd lists no member %s", cp.name)
	case m.Learner:
		return fmt.Errorf("its etcd member is a learner")
	case unhealthy[m.ID] != nil:
		return fmt.Errorf("its etcd member is unhealthy: %w", unhealthy[m.ID])
	}
	released, err := cli.ReleaseLease(ctx, etcdRestartKey, cp.name, r.lease, etcdRestartMark)
	if released {
		log.Printf("kubernetes: released the restart reservation of the renewal of the control plane's certificates")
	}
	return err
}

// memberNamed returns the member with the name.
func memberNamed(members []etcd.Member, name string) (etcd.Member, bool) {
	for _, m := range members {
		if m.Name != "" && m.Name == name {
			return m, true
		}
	}
	return etcd.Member{}, false
}
