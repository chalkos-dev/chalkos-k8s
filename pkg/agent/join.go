// The comments // --8<-- mark the section the docs include.

package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"k8s.io/client-go/kubernetes"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// errBootstrapped ends the join: the node was bootstrapped or joined in the meantime.
var errBootstrapped = errors.New("the node is bootstrapped")

// errLeft ends the join: the node left etcd and can only join again after a reinstall.
var errLeft = errors.New("the node left etcd; reinstall it to join the cluster again")

// errMemberRemoved stops the join: an operator removed the member that the node started etcd with.
// Joining again would start etcd with that member's data.
var errMemberRemoved = errors.New("the node's etcd member was removed while joining")

// errEarlierData refuses a new join, because etcd would start with the data of an earlier
// membership.
var errEarlierData = errors.New("etcd data from an earlier membership is present on VAR")

// recovery adds to err what the operator has to do: take the node out of etcd and reinstall it.
func recovery(err error, node string) error {
	return fmt.Errorf("%w; run chalkctl k8s etcd-leave --node %s and reinstall the node", err, node)
}

// waitingError means the cluster to join does not exist yet.
type waitingError struct{ err error }

func (e waitingError) Error() string { return e.err.Error() }
func (e waitingError) Unwrap() error { return e.err }

// waitingForCluster returns the state of a control-plane node that is not bootstrapped and finds no
// cluster to join at the endpoint.
func waitingForCluster(c k8s.Cluster) string {
	return "waiting for the cluster at " + c.Endpoint + "; bootstrap only the first control plane of a new cluster"
}

// startJoin runs the join's loop unless it runs already.
func (k *side) startJoin() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.joining || k.stopped {
		return
	}
	k.joining = true
	g := k.loops()
	g.Go("the join", func(ctx context.Context) { k.superviseJoin(ctx, g) })
}

// setJoinStep records for the node's status what the join is doing, or why its last attempt failed.
func (k *side) setJoinStep(step string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.joinStep, k.joinWaiting = step, false
}

// setJoinWaiting records that the join finds no cluster at the endpoint, and why.
func (k *side) setJoinWaiting(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.joinStep, k.joinWaiting = err.Error(), true
}

// joinStatus returns the state of a control plane that is not bootstrapped. joining says whether
// the node has the join's marker. Once the join has started, the state shows its step or last
// error, even while the cluster cannot be reached or after the agent restarted.
func (k *side) joinStatus(c k8s.Cluster, joining bool) string {
	k.mu.Lock()
	step, waiting := k.joinStep, k.joinWaiting
	k.mu.Unlock()
	switch {
	case !joining && (waiting || step == ""):
		return waitingForCluster(c)
	case step == "":
		step = "resuming the join"
	}
	return "joining the cluster at " + c.Endpoint + ": " + step
}

// superviseJoin tries to join the cluster until the node is an etcd voter, then starts the control
// plane's loop in its own group g. It stops if the node was bootstrapped instead.
func (k *side) superviseJoin(ctx context.Context, g *loopGroup) {
	retry := k.timing.JoinRetry
	defer func() {
		k.mu.Lock()
		// After a stop, startLoops may already have started another join, whose flag must stay.
		if k.group == g {
			k.joining = false
		}
		k.mu.Unlock()
	}()
	// Log a repeated failure only once.
	var logged string
	logChange := func(msg string) {
		if msg != logged {
			logged = msg
			log.Print(msg)
		}
	}
	for {
		err := k.joinOnce(ctx)
		_, waiting := errors.AsType[waitingError](err)
		_, stale := errors.AsType[*etcd.StaleMemberError](err)
		_, split := errors.AsType[*etcd.SplitError](err)
		switch {
		case err == nil:
			log.Print("kubernetes: joined the cluster; the control plane starts")
			k.setJoinStep("")
			k.mu.Lock()
			// Do not start it if stop ended the loops in the meantime.
			if k.group == g {
				k.startLocked()
			}
			k.mu.Unlock()
			return
		case errors.Is(err, errBootstrapped), errors.Is(err, errLeft):
			k.setJoinStep("")
			return
		case waiting, errors.Is(err, knode.ErrNotPrepared):
		case stale, split, errors.Is(err, errEarlierData):
			logChange(fmt.Sprintf("kubernetes: %v", err))
		case errors.Is(err, errMemberRemoved):
			log.Printf("kubernetes: %v", err)
			k.setJoinStep(err.Error())
			return
		default:
			logChange(fmt.Sprintf("kubernetes: joining the cluster: %v; trying again every %v", err, retry))
			k.setJoinStep(fmt.Sprintf("%v; trying again", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// joinOnce makes the node an etcd voter of the cluster at the endpoint. It adds the node as a
// learner, starts its etcd, promotes it once it caught up, and then renders the rest of the control
// plane.
//
// A node with a pin remembers that it added itself and continues where it stopped. Without a pin,
// an existing member that looks like this node is stale, and the join stops.
func (k *side) joinOnce(ctx context.Context) error {
	if err := k.mayJoin(); err != nil {
		return err
	}
	if err := k.state.CheckPrepared(); err != nil {
		return err
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return err
	}
	c, err := k.cluster()
	if err != nil {
		return err
	}
	n, err := k8s.ReadNode(k.state.NodeFile)
	if err != nil {
		return err
	}
	ips, err := k.state.ReadNodeIPs()
	if err != nil {
		return err
	}
	endpoints, err := k.hooks.EtcdEndpoints(ctx, c, share, ips)
	if err != nil {
		k.setJoinWaiting(err)
		return waitingError{err}
	}
	k.setJoinStep("checking etcd's members")
	cli, err := k.dialEtcd(c, share, endpoints...)
	if err != nil {
		return err
	}
	defer cli.Close()
	// Make sure all endpoints belong to one cluster, and talk only to those that confirmed it.
	rctx, cancel := k.etcdRequest(ctx)
	answered, err := cli.OneCluster(rctx, endpoints)
	cancel()
	if _, ok := errors.AsType[*etcd.SplitError](err); ok {
		k.setJoinStep(err.Error())
		return err
	}
	if err != nil {
		return err
	}
	cli.SetEndpoints(answered...)

	// While the node joins, this lock makes a bootstrap fail.
	k.membership.Lock()
	defer k.membership.Unlock()
	if err := k.mayJoin(); err != nil {
		return err
	}
	pin, err := k.state.ReadPin()
	if err != nil {
		return err
	}
	peerURL := k8s.EtcdPeerURL(ips[0])
	rctx, cancel = k.etcdRequest(ctx)
	members, err := cli.Members(rctx)
	cancel()
	if err != nil {
		return err
	}
	own, ok, err := etcd.Own(members, n.Name, peerURL, pin != nil)
	if stale, ok := errors.AsType[*etcd.StaleMemberError](err); ok {
		name := stale.Member.Name
		if name == "" {
			name = fmt.Sprintf("%x", stale.Member.ID)
		}
		k.setJoinStep(fmt.Sprintf("%v; remove it with chalkctl k8s etcd-remove-member --member %s", err, name))
		return err
	}
	if err != nil {
		return err
	}
	if !ok {
		if err := k.checkFreshJoin(n.Name); err != nil {
			k.setJoinStep(err.Error())
			return err
		}
	}
	// --8<-- [start:join]
	// Write the marker first. From here on the node may be a member, even if the reply to its
	// addition is lost, so it must never bootstrap its own cluster.
	if err := k.state.MarkJoining(c.Endpoint); err != nil {
		return err
	}
	var initialCluster string
	if ok {
		initialCluster = etcd.InitialCluster(members, own.ID, n.Name)
	} else {
		// The peers know the member by the addresses it was added with, so pin them.
		if pin == nil {
			if err := k.state.WritePin(ips); err != nil {
				return err
			}
		}
		rctx, cancel := k.etcdRequest(ctx)
		own, initialCluster, err = cli.AddLearner(rctx, n.Name, peerURL)
		cancel()
		if err != nil {
			return err
		}
	}
	if err := k.state.WriteInitialCluster(initialCluster); err != nil {
		return err
	}
	if err := k.state.RenderEtcd(); err != nil {
		return fmt.Errorf("render etcd: %w", err)
	}
	k.setJoinStep(fmt.Sprintf("etcd member %x catches up", own.ID))
	promoteTimeout := k.timing.PromoteTimeout
	pctx, cancel := context.WithTimeout(ctx, promoteTimeout)
	defer cancel()
	switch err := cli.Promote(pctx, own.ID, k.timing.Poll, k.timing.EtcdTimeout); {
	case errors.Is(err, etcd.ErrMemberRemoved):
		return recovery(errMemberRemoved, n.Name)
	case err != nil && ctx.Err() == nil && pctx.Err() != nil:
		return fmt.Errorf("etcd member %x did not catch up with the leader within %v", own.ID, promoteTimeout)
	case err != nil:
		return err
	}
	if err := k.state.MarkEtcdInitialised(time.Now()); err != nil {
		return err
	}
	if err := k.state.RenderStaticPods(); err != nil {
		return fmt.Errorf("render the static pods: %w", err)
	}
	// This comes last: a node marked as bootstrapped renders its static pods at boot and no longer
	// joins.
	return k.state.MarkJoined(time.Now())
	// --8<-- [end:join]
}

// etcdEndpoints lists the client URLs of the etcd members other than the node's own. It reads them
// from the mirror pods of etcd's static pods, through the API server at the endpoint.
func (k *side) etcdEndpoints(ctx context.Context, c k8s.Cluster, share kpki.Secrets, self []netip.Addr) ([]string, error) {
	// Dial the endpoint's address instead of its host name, so a joining node needs no DNS.
	cfg, err := newCredential(share, time.Now).restConfig(c.EndpointDialURL())
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 10 * time.Second
	defer cfg.Transport.(*http.Transport).CloseIdleConnections()
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return etcd.EndpointsFromPods(ctx, client, self)
}

// clusterAnswers reports whether the API server at the endpoint presents a certificate of the
// materials' CA, as the cluster's API servers do.
//
// A refused, timed-out or closed connection means there is no cluster. The first bootstrap behind a
// VIP relies on this, as no node holds the VIP yet. If the materials' CA does not verify the
// certificate, the API server belongs to another CA, for example because the node was installed
// from another secrets file. The error is then a foreignCAError.
//
// An unusable endpoint or CA bundle is an error too, because it would otherwise look like no
// cluster.
func clusterAnswers(ctx context.Context, c k8s.Cluster, share kpki.Secrets) (bool, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return false, fmt.Errorf("the cluster endpoint: %w", err)
	}
	roots, err := pki.BundlePool(share.CABundle())
	if err != nil {
		return false, fmt.Errorf("the share's CA: %w", err)
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	// Dial the endpoint's first address, so the check needs no DNS. The certificate is still
	// verified for the endpoint's host, which it includes beside the addresses.
	host := u.Hostname()
	if len(c.EndpointAddresses) > 0 {
		host = c.EndpointAddresses[0].Unmap().String()
	}
	d := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 5 * time.Second},
		Config:    &tls.Config{RootCAs: roots, ServerName: u.Hostname(), MinVersion: tls.VersionTLS12},
	}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return false, foreignCAError{endpoint: c.Endpoint, err: err}
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return false, foreignCAError{endpoint: c.Endpoint, err: err}
	}
	if err != nil {
		return false, nil
	}
	conn.Close()
	return true, nil
}

// foreignCAError means an API server answers at the endpoint with a certificate the materials' CA
// does not verify.
type foreignCAError struct {
	endpoint string
	err      error
}

func (e foreignCAError) Error() string {
	return fmt.Sprintf("an API server of another CA answers at %s (%v)", e.endpoint, e.err)
}

func (e foreignCAError) Unwrap() error { return e.err }

// mayJoin refuses the join on a node that is bootstrapped or left etcd.
func (k *side) mayJoin() error {
	m, _, err := k.state.ReadMembership()
	switch {
	case err != nil:
		return err
	case m == knode.MembershipBootstrapped:
		return errBootstrapped
	case m == knode.MembershipLeft:
		return errLeft
	}
	return nil
}

// checkFreshJoin runs when etcd has no member of the node, and refuses to add one if etcd already
// ran here. Either the member it started etcd with was removed, or the data is from an earlier
// membership. It deletes nothing; the error tells the operator to take the node out of etcd.
func (k *side) checkFreshJoin(node string) error {
	_, leftovers, err := k.state.ReadMembership()
	switch {
	case err != nil:
		return err
	case leftovers.InitialCluster:
		return recovery(errMemberRemoved, node)
	case leftovers.EtcdData:
		return recovery(errEarlierData, node)
	}
	return nil
}
