package vip

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd/etcdtest"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// fakeAddresses stands for a node's VIPs; holders counts the nodes that hold them.
type fakeAddresses struct {
	held     atomic.Bool
	released atomic.Int32
	holders  *holders
	// releasedAt is when the node released addresses it held, in order.
	mu         sync.Mutex
	releasedAt []time.Time
	// failing is how many releases fail from now, leaving the addresses on the node; failed counts
	// the releases that failed.
	failing, failed int
}

type holders struct {
	mu       sync.Mutex
	now, max int
}

func (h *holders) change(d int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now += d
	h.max = max(h.max, h.now)
}

func (h *holders) count() (now, most int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now, h.max
}

func (f *fakeAddresses) Acquire() error {
	if !f.held.Swap(true) {
		f.holders.change(1)
	}
	return nil
}

func (f *fakeAddresses) Release() error {
	f.mu.Lock()
	if f.failing > 0 {
		f.failing--
		f.failed++
		f.mu.Unlock()
		return errors.New("the VIPs are still there after their removal")
	}
	f.mu.Unlock()
	if f.held.Swap(false) {
		f.mu.Lock()
		f.releasedAt = append(f.releasedAt, time.Now())
		f.mu.Unlock()
		f.holders.change(-1)
	}
	f.released.Add(1)
	return nil
}

// failReleases makes the next n releases fail.
func (f *fakeAddresses) failReleases(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing = n
}

// failedReleases counts the releases that failed.
func (f *fakeAddresses) failedReleases() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

// releases are the times of the releases of addresses the node held.
func (f *fakeAddresses) releases() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.releasedAt)
}

// electionNode is a control plane taking part in the election, healthy while healthy is set.
type electionNode struct {
	election *Election
	addrs    *fakeAddresses
	healthy  atomic.Bool
	// renewals counts the renewals of its leases that succeeded.
	renewals atomic.Int32
	stop     context.CancelFunc
	done     chan struct{}
	// err is why its election ended, once done is closed.
	err error
}

// electionTTL is the lifetime in seconds of the leases in the election tests. Each renewal gets a
// sixth of it, and the holder releases the VIPs a quarter of it before etcd may let the lease
// expire: a lifetime of seconds keeps a busy machine's delays well within both.
// The tests run in parallel, each with an etcd member of its own, as they mostly wait for leases.
const electionTTL = 6

// startElection runs the election of n nodes on the etcd cluster of m.
func startElection(t *testing.T, ca pki.CertKey, m *etcdtest.Member, n int) ([]*electionNode, *holders) {
	t.Helper()
	h := &holders{}
	var nodes []*electionNode
	for i := range n {
		nodes = append(nodes, startNode(t, ca, m.ClientURL, "cp"+string(rune('1'+i)), electionTTL, h))
	}
	return nodes, h
}

// startNode runs the election on a node of the name that reaches etcd at url, with a lease of
// ttl seconds.
func startNode(t *testing.T, ca pki.CertKey, url, name string, ttl int, h *holders) *electionNode {
	t.Helper()
	return startNodeWith(t, ca, url, name, ttl, h, nil)
}

// startNodeWith is startNode with the election changed by configure before it runs.
func startNodeWith(t *testing.T, ca pki.CertKey, url, name string, ttl int, h *holders, configure func(*Election)) *electionNode {
	t.Helper()
	cli, err := etcd.Dial([]string{url}, etcdtest.ClientTLS(t, ca))
	if err != nil {
		t.Fatal(err)
	}
	node := &electionNode{addrs: &fakeAddresses{holders: h}, done: make(chan struct{})}
	node.healthy.Store(true)
	node.election = &Election{
		Client:    cli.Client,
		Name:      name,
		Healthy:   func(context.Context) bool { return node.healthy.Load() },
		Addresses: node.addrs,
		TTL:       ttl,
		Interval:  50 * time.Millisecond,
		Holding:   &Ownership{},
	}
	t.Cleanup(node.election.Close)
	if configure != nil {
		configure(node.election)
	}
	keepAlive := node.election.keepAlive
	if keepAlive == nil {
		keepAlive = cli.KeepAliveOnce
	}
	node.election.keepAlive = func(ctx context.Context, id clientv3.LeaseID) (*clientv3.LeaseKeepAliveResponse, error) {
		resp, err := keepAlive(ctx, id)
		if err == nil && resp.TTL > 0 {
			node.renewals.Add(1)
		}
		return resp, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	node.stop = cancel
	go func() {
		defer close(node.done)
		node.err = node.election.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-node.done })
	return node
}

// holder waits until exactly one node holds the VIPs and returns it.
func holder(t *testing.T, nodes []*electionNode) *electionNode {
	t.Helper()
	var found *electionNode
	testwait.Eventually(t, "one holder of the VIPs", func() bool {
		found = nil
		count := 0
		for _, n := range nodes {
			if n.addrs.held.Load() {
				found = n
				count++
			}
		}
		return count == 1 && found.election.Holding.Holds()
	})
	return found
}

func TestVIPOneHolder(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	nodes, h := startElection(t, ca, m, 3)
	first := holder(t, nodes)
	// Three renewals span the lease's lifetime.
	renewed := first.renewals.Load()
	testwait.Eventually(t, "renewals of the holder's lease", func() bool { return first.renewals.Load() >= renewed+3 })
	if now, most := h.count(); now != 1 || most != 1 {
		t.Errorf("%d nodes hold the VIPs, at most %d; want one", now, most)
	}
	if holder(t, nodes) != first {
		t.Error("the VIPs moved while their holder was healthy")
	}
	// Every node released what an earlier chalkd might have left behind before it campaigned.
	for _, n := range nodes {
		if n.addrs.released.Load() == 0 {
			t.Error("a node campaigned without releasing leftovers first")
		}
	}
}

// A holder whose API server turns unhealthy releases the VIPs and resigns; another healthy node
// takes them.
func TestVIPMovesWhenUnhealthy(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	nodes, h := startElection(t, ca, m, 2)
	first := holder(t, nodes)
	first.healthy.Store(false)
	testwait.Eventually(t, "the unhealthy node to release the VIPs", func() bool { return !first.addrs.held.Load() })
	if second := holder(t, nodes); second == first {
		t.Fatal("the unhealthy node holds the VIPs again")
	}
	second := holder(t, nodes)
	// Healthy again, it campaigns and waits as a standby while its lease is renewed.
	first.healthy.Store(true)
	campaigning(t, second.election.Client, 2)
	renewed := first.renewals.Load()
	testwait.Eventually(t, "renewals of the standby's lease", func() bool { return first.renewals.Load() >= renewed+2 })
	if holder(t, nodes) != second {
		t.Error("the VIPs moved back")
	}
	if _, most := h.count(); most != 1 {
		t.Errorf("at most %d nodes held the VIPs at once", most)
	}
}

// A holder that stands down releases the VIPs and resigns while its API server is healthy, so a
// standby takes them over at once, without waiting for the lease to expire; it campaigns again
// once the time passed.
func TestVIPStandDown(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	// Leases of a minute: a takeover that waited for one to expire takes that long.
	var nodes []*electionNode
	for _, name := range []string{"cp1", "cp2"} {
		nodes = append(nodes, startNodeWith(t, ca, m.ClientURL, name, 60, h, func(e *Election) { e.StandDown = &StandDown{} }))
	}
	first := holder(t, nodes)
	campaigning(t, first.election.Client, 2)
	stood := time.Now()
	first.election.StandDown.For(time.Hour)
	second := nodes[0]
	if second == first {
		second = nodes[1]
	}
	testwait.Eventually(t, "the standby to take the VIPs", func() bool { return !first.addrs.held.Load() && second.addrs.held.Load() })
	if d := time.Since(stood); d > 10*time.Second {
		t.Errorf("the standby took the VIPs %v after the holder stood down", d)
	}
	// Standing down, the first node does not campaign; once it no longer does, it does again.
	campaigning(t, second.election.Client, 1)
	first.election.StandDown.For(0)
	campaigning(t, second.election.Client, 2)
	if holder(t, nodes) != second {
		t.Error("the VIPs moved back")
	}
	if _, most := h.count(); most != 1 {
		t.Errorf("at most %d nodes held the VIPs at once", most)
	}
}

// A holder that hands the VIPs off while their removal fails tries again, and resigns only once
// they are gone: the standby never holds them while the holder still does.
func TestVIPHandOffWaitsForTheRemoval(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	nodes, h := startElection(t, ca, m, 2)
	first := holder(t, nodes)
	campaigning(t, first.election.Client, 2)
	first.addrs.failReleases(3)
	first.healthy.Store(false)
	testwait.Eventually(t, "the unhealthy node to release the VIPs", func() bool { return !first.addrs.held.Load() })
	if second := holder(t, nodes); second == first {
		t.Fatal("the unhealthy node holds the VIPs")
	}
	if n := first.addrs.failedReleases(); n != 3 {
		t.Errorf("%d releases failed before the handoff, want 3", n)
	}
	if first.election.Holding.Holds() {
		t.Error("the former holder still counts as holding the VIPs")
	}
	if _, most := h.count(); most != 1 {
		t.Errorf("%d nodes held the VIPs at once", most)
	}
}

// A holder whose removal of the VIPs keeps failing resigns once it can no longer count on its
// lease, keeps trying to remove them and counts as holding them, and campaigns only once they
// are gone.
func TestVIPRemovalKeepsFailing(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	nodes, _ := startElection(t, ca, m, 2)
	first := holder(t, nodes)
	second := nodes[0]
	if second == first {
		second = nodes[1]
	}
	campaigning(t, first.election.Client, 2)
	first.addrs.failReleases(1 << 30)
	first.healthy.Store(false)
	testwait.Eventually(t, "the standby to take the VIPs", func() bool { return second.addrs.held.Load() })
	if n := first.addrs.failedReleases(); n < 3 {
		t.Errorf("%d releases failed before the holder resigned, want it to try again", n)
	}
	if !first.election.Holding.Holds() || first.election.Holding.RemovalFailed() == nil {
		t.Error("the node whose removal of the VIPs failed does not count as holding them")
	}
	// Healthy again, it keeps trying to remove them rather than campaign.
	first.healthy.Store(true)
	failed := first.addrs.failedReleases()
	testwait.Eventually(t, "more attempts to remove the VIPs", func() bool { return first.addrs.failedReleases() >= failed+3 })
	campaigning(t, second.election.Client, 1)
	first.addrs.failReleases(0)
	testwait.Eventually(t, "the removal", func() bool { return !first.election.Holding.Holds() })
	campaigning(t, second.election.Client, 2)
}

// A node that cannot remove VIPs an earlier chalkd left behind does not campaign until it did.
func TestVIPLeftoversBlockTheCampaign(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	first := startNodeWith(t, ca, m.ClientURL, "cp1", electionTTL, h, func(e *Election) {
		f := e.Addresses.(*fakeAddresses)
		f.held.Store(true)
		h.change(1)
		f.failReleases(1 << 30)
	})
	testwait.Eventually(t, "attempts to remove the leftovers", func() bool { return first.addrs.failedReleases() >= 3 })
	if !first.election.Holding.Holds() {
		t.Error("the node with leftovers it cannot remove does not count as holding the VIPs")
	}
	campaigning(t, first.election.Client, 0)
	first.addrs.failReleases(0)
	holder(t, []*electionNode{first})
	if _, most := h.count(); most != 1 {
		t.Errorf("%d nodes held the VIPs at once", most)
	}
}

// A holder whose lease etcd revoked, as when it lost touch with etcd, releases the VIPs.
func TestVIPReleasedOnLeaseLoss(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	nodes, _ := startElection(t, ca, m, 1)
	first := holder(t, nodes)
	released := first.addrs.released.Load()
	cli := first.election.Client
	resp, err := cli.Get(context.Background(), electionPrefix, clientv3.WithFirstCreate()...)
	if err != nil || len(resp.Kvs) != 1 {
		t.Fatalf("the election's leader: %v, %v", resp, err)
	}
	if _, err := cli.Revoke(context.Background(), clientv3.LeaseID(resp.Kvs[0].Lease)); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the release", func() bool { return first.addrs.released.Load() > released })
	// Healthy, it campaigns with a new lease and holds them again.
	holder(t, nodes)
}

// A stopping chalkd releases the VIPs.
func TestVIPReleasedOnStop(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	nodes, h := startElection(t, ca, m, 1)
	first := holder(t, nodes)
	first.stop()
	<-first.done
	if now, _ := h.count(); now != 0 || first.election.Holding.Holds() {
		t.Error("a stopped node holds the VIPs")
	}
}

// A stopping holder resigns, so the next candidate takes the VIPs without waiting for its lease
// to expire.
func TestVIPResignedOnStop(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	current := startNode(t, ca, m.ClientURL, "cp1", 60, h)
	holder(t, []*electionNode{current})
	for i := range 4 {
		next := startNode(t, ca, m.ClientURL, "cp"+string(rune('2'+i)), 60, h)
		campaigning(t, current.election.Client, 2)
		stopped := time.Now()
		current.stop()
		<-current.done
		testwait.Eventually(t, "the next candidate to hold the VIPs", func() bool { return next.addrs.held.Load() })
		if d := time.Since(stopped); d > 10*time.Second {
			t.Fatalf("the next candidate took the VIPs %v after the holder stopped", d)
		}
		current = next
	}
	if _, most := h.count(); most != 1 {
		t.Errorf("%d nodes held the VIPs at once", most)
	}
}

// A holder cut off from etcd releases the VIPs before etcd lets its lease expire, and so before
// another node takes them, also when etcd's replies reached it late.
func TestVIPReleasedBeforeLeaseExpires(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	proxy := etcdtest.NewProxy(t, m.ClientURL, 400*time.Millisecond)
	first := startNode(t, ca, proxy.URL, "cp1", electionTTL, h)
	holder(t, []*electionNode{first})
	second := startNode(t, ca, m.ClientURL, "cp2", electionTTL, h)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cli := second.election.Client
	resp, err := cli.Get(ctx, electionPrefix, clientv3.WithFirstCreate()...)
	if err != nil || len(resp.Kvs) != 1 {
		t.Fatalf("the election's leader: %v, %v", resp, err)
	}
	lease := clientv3.LeaseID(resp.Kvs[0].Lease)
	// Renewals go back and forth a few times.
	renewed := first.renewals.Load()
	testwait.Eventually(t, "renewals of the holder's lease", func() bool { return first.renewals.Load() >= renewed+2 })
	revoked := make(chan time.Time, 1)
	go func() {
		if poll.UntilDone(ctx, "", 10*time.Millisecond, func(ctx context.Context) error {
			if ttl, err := cli.TimeToLive(ctx, lease); err != nil || ttl.TTL != -1 {
				return errors.New("the lease lives")
			}
			return nil
		}) == nil {
			revoked <- time.Now()
		}
	}()
	proxy.Pause()
	var revokedAt time.Time
	select {
	case revokedAt = <-revoked:
	case <-time.After(time.Minute):
		t.Fatal("etcd did not revoke the lease of the cut-off holder")
	}
	testwait.Eventually(t, "the second node to hold the VIPs", func() bool { return second.addrs.held.Load() })
	if first.addrs.held.Load() {
		t.Fatal("the cut-off holder holds the VIPs")
	}
	releases := first.addrs.releases()
	releasedAt := releases[len(releases)-1]
	if !releasedAt.Before(revokedAt) {
		t.Errorf("the cut-off holder released the VIPs %v after etcd revoked its lease", releasedAt.Sub(revokedAt))
	}
	if _, most := h.count(); most != 1 {
		t.Errorf("%d nodes held the VIPs at once", most)
	}
}

// stalledStandby runs the election of a holder and a standby whose campaign waits for the holder's
// key to go, then lets the standby's connection to etcd stay open but no longer answer.
func stalledStandby(t *testing.T) (first, standby *electionNode) {
	t.Helper()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	first = startNode(t, ca, m.ClientURL, "cp1", electionTTL, h)
	holder(t, []*electionNode{first})
	proxy := etcdtest.NewProxy(t, m.ClientURL, 0)
	standby = startNode(t, ca, proxy.URL, "cp2", electionTTL, h)
	campaigning(t, first.election.Client, 2)
	// Renewals sent after its key was written return after the reply to its campaign: it waits
	// for the holder's key to go.
	renewed := standby.renewals.Load()
	testwait.Eventually(t, "renewals of the standby's lease", func() bool { return standby.renewals.Load() >= renewed+2 })
	proxy.Pause()
	return first, standby
}

// campaigning waits until n nodes campaign in the election, cli reaching its etcd.
func campaigning(t *testing.T, cli *clientv3.Client, n int64) {
	t.Helper()
	testwait.Eventually(t, "the campaigns", func() bool {
		resp, err := cli.Get(context.Background(), electionPrefix, clientv3.WithPrefix(), clientv3.WithCountOnly())
		return err == nil && resp.Count == n
	})
}

// waitStalled waits for the election of the standby to end, which it must once its cancelled
// campaign gave up resigning.
func waitStalled(t *testing.T, first, standby *electionNode, want error) {
	t.Helper()
	select {
	case <-standby.done:
	case <-time.After(cleanupTimeout + 3*time.Second):
		// Unblock the election, so the test's cleanup does not wait for it forever.
		standby.election.Close()
		<-standby.done
		t.Fatal("the standby's election did not end while etcd did not answer")
	}
	if standby.err != want {
		t.Errorf("the standby's election ended with %v, want %v", standby.err, want)
	}
	if standby.addrs.held.Load() || !first.addrs.held.Load() {
		t.Error("the VIPs moved to the standby")
	}
}

// A stopping standby whose connection to etcd stays open but no longer answers stops in time:
// the resignation the cancelled campaign starts on its own would wait for an answer forever.
func TestVIPStandbyStopsWhenEtcdStalls(t *testing.T) {
	t.Parallel()
	first, standby := stalledStandby(t)
	standby.stop()
	waitStalled(t, first, standby, context.Canceled)
}

// A standby whose API server turned unhealthy while its connection to etcd stalled leaves the
// election, which starts again with a new connection.
func TestVIPUnhealthyStandbyLeavesWhenEtcdStalls(t *testing.T) {
	t.Parallel()
	first, standby := stalledStandby(t)
	standby.healthy.Store(false)
	waitStalled(t, first, standby, ErrEtcdStalled)
}

// A healthy holder whose lease is renewed keeps the VIPs, also over a slow network.
func TestVIPKeptWhileRenewed(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	proxy := etcdtest.NewProxy(t, m.ClientURL, 200*time.Millisecond)
	first := startNode(t, ca, proxy.URL, "cp1", electionTTL, h)
	holder(t, []*electionNode{first})
	released := first.addrs.released.Load()
	// Three renewals span the lease's lifetime.
	renewed := first.renewals.Load()
	testwait.Eventually(t, "renewals of the holder's lease", func() bool { return first.renewals.Load() >= renewed+3 })
	if first.addrs.released.Load() != released || !first.addrs.held.Load() {
		t.Error("the holder dropped the VIPs while its lease was renewed")
	}
}

// A healthy holder keeps the VIPs when one renewal of its lease stalls: the next one is tried
// once the stalled one timed out, in time before the holder would have to release them.
func TestVIPKeptWhenOneRenewalStalls(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	var calls atomic.Int32
	first := startNodeWith(t, ca, m.ClientURL, "cp1", electionTTL, h, func(v *Election) {
		v.keepAlive = func(ctx context.Context, id clientv3.LeaseID) (*clientv3.LeaseKeepAliveResponse, error) {
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return v.Client.KeepAliveOnce(ctx, id)
		}
	})
	holder(t, []*electionNode{first})
	released := first.addrs.released.Load()
	// The third renewal starts after the holder would have released the VIPs without the second.
	testwait.Eventually(t, "the stalled renewal and later ones", func() bool { return calls.Load() >= 3 })
	if first.addrs.released.Load() != released || !first.addrs.held.Load() {
		t.Error("the holder dropped the VIPs after one stalled renewal")
	}
}

// A holder whose renewals keep failing releases the VIPs before etcd could let the lease expire
// after the last renewal that succeeded.
func TestVIPReleasedWhenRenewalsFail(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	h := &holders{}
	var failing atomic.Bool
	var failed atomic.Int32
	var mu sync.Mutex
	var lastSent time.Time
	first := startNodeWith(t, ca, m.ClientURL, "cp1", electionTTL, h, func(v *Election) {
		v.keepAlive = func(ctx context.Context, id clientv3.LeaseID) (*clientv3.LeaseKeepAliveResponse, error) {
			if failing.Load() {
				failed.Add(1)
				return nil, context.DeadlineExceeded
			}
			sent := time.Now()
			resp, err := v.Client.KeepAliveOnce(ctx, id)
			if err == nil {
				mu.Lock()
				lastSent = sent
				mu.Unlock()
			}
			return resp, err
		}
	})
	holder(t, []*electionNode{first})
	testwait.Eventually(t, "a renewal", func() bool { return first.renewals.Load() > 0 })
	// The node campaigns again after the release, as only its renewals fail, so it may hold and
	// release the VIPs again before the test looks: the first release after the failures counts.
	before := len(first.addrs.releases())
	failing.Store(true)
	testwait.Eventually(t, "the release", func() bool { return len(first.addrs.releases()) > before })
	releasedAt := first.addrs.releases()[before]
	mu.Lock()
	last := lastSent
	mu.Unlock()
	expiry := last.Add(electionTTL * time.Second)
	if last.IsZero() {
		t.Fatal("no renewal succeeded before they failed")
	}
	if !releasedAt.Before(expiry) {
		t.Errorf("the holder released the VIPs %v after etcd could let its lease expire", releasedAt.Sub(expiry))
	}
	if failed.Load() < 2 {
		t.Errorf("%d failed renewals before the release, want retries", failed.Load())
	}
}
