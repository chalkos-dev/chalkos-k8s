// Package vip keeps the cluster's virtual IPs on one control plane. The node that leads an etcd
// election adds them to an interface, so that it gets their traffic, and removes them when it stops
// leading. In l2 mode it announces them to its neighbours on the link. In routed mode a routing
// daemon on the node announces them.
package vip

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

// electionPrefix is the etcd key prefix of the election. The leader has the VIPs.
const electionPrefix = "/chalkos/vip"

// cleanupTimeout limits how long resigning from the election and revoking its lease may each take.
// Both also run while the election stops.
const cleanupTimeout = 3 * time.Second

// The defaults that chalkd uses for an Election's TTL and Interval.
const (
	DefaultTTL      = 10
	DefaultInterval = 2 * time.Second
)

// releaseMargin is how long before etcd may let the lease expire the node releases the VIPs. For
// short leases it is a quarter of the lease's lifetime, if that is less.
const releaseMargin = 2 * time.Second

// failures is how many health checks in a row must fail before the node resigns.
const failures = 3

// releaseRetry is the time between two attempts to remove the VIPs while the node still leads.
const releaseRetry = 250 * time.Millisecond

// ErrEtcdStalled means that etcd did not answer in time when a cancelled campaign resigned, and
// that the election's client was closed.
var ErrEtcdStalled = errors.New("etcd did not answer the resignation from the VIP election")

// Holder adds the virtual IPs to the node and removes them.
type Holder interface {
	// Acquire adds the addresses to the node and, in l2 mode, announces them. If it is called
	// again, it adds only the missing ones and announces only those.
	Acquire() error
	// Release removes the addresses from the node and checks that they are gone. After an error the
	// node may still have some of them.
	Release() error
}

// Election keeps the VIPs on this node while it leads the etcd election. The node takes part only
// while its API server is healthy.
type Election struct {
	// Client connects to etcd. The election owns it: it is closed by Close, or when a campaign
	// stalled.
	Client *clientv3.Client
	// Name is the node's name, and the leader's value in the election.
	Name string
	// Healthy reports whether the node's API server is ready.
	Healthy   func(ctx context.Context) bool
	Addresses Holder
	// TTL is the lease's lifetime in seconds. If the node with the VIPs fails, no node has them for
	// about this long.
	TTL int
	// Interval is the time between two health checks, and between two checks for missing VIPs.
	Interval time.Duration
	// Holding records whether the node has the VIPs.
	Holding *Ownership
	// StandDown keeps the node out of the election while it is set. If it is nil, the node always
	// takes part.
	StandDown *StandDown
	// keepAlive renews the lease once. If it is nil, the client's KeepAliveOnce is used.
	keepAlive func(context.Context, clientv3.LeaseID) (*clientv3.LeaseKeepAliveResponse, error)
	// closed makes sure that the client is closed only once, after its campaign stalled or the
	// election ended.
	closed sync.Once
}

// Close closes the client. Further calls do nothing.
func (e *Election) Close() {
	e.closed.Do(func() { e.Client.Close() })
}

// Run takes part in the election until ctx ends or its client is closed. It releases the VIPs
// before it returns.
//
// It campaigns only once the node has none of the VIPs. The node may still have some if an earlier
// chalkd stopped without releasing them, or if their removal failed before the node resigned.
func (e *Election) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if e.withdraw(ctx, e.Interval, nil) != nil || !e.StandDown.wait(ctx) || !e.waitHealthy(ctx) {
			break
		}
		err := e.lead(ctx)
		if ctx.Err() == nil && e.Client.Ctx().Err() != nil {
			// The caller starts the election again with a new connection.
			return ErrEtcdStalled
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("kubernetes: the VIP election: %v", err)
			select {
			case <-ctx.Done():
			case <-time.After(e.Interval):
			}
		}
	}
	return ctx.Err()
}

// waitHealthy waits until the API server is ready. It returns false if ctx ends first.
func (e *Election) waitHealthy(ctx context.Context) bool {
	for !e.Healthy(ctx) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(e.Interval):
		}
	}
	return true
}

// errLeaseLost means that etcd no longer has the lease with which the node led the election.
var errLeaseLost = errors.New("lost the lease of the VIPs")

// errLeaseUnrenewed means that the node could not renew the lease in time. etcd may let it expire,
// and another node may then take the VIPs.
var errLeaseUnrenewed = errors.New("could not renew the lease of the VIPs in time")

// lead campaigns with a new lease and keeps the VIPs on the node while it leads. It stops when the
// API server becomes unhealthy, the node stands down, the lease is lost or cannot be renewed in
// time, or ctx ends.
//
// It releases the VIPs before it resigns. If their removal fails, it tries again until etcd may let
// the lease expire, but not for longer than the lease's lifetime. Then it resigns anyway, and Run
// continues to remove them.
func (e *Election) lead(ctx context.Context) error {
	sent := time.Now()
	gctx, cancel := context.WithTimeout(ctx, time.Duration(e.TTL)*time.Second)
	grant, err := e.Client.Grant(gctx, int64(e.TTL))
	cancel()
	if err != nil {
		return err
	}
	ttl := time.Duration(grant.TTL) * time.Second
	renewed := &renewals{last: sent, notify: make(chan struct{}, 1)}
	rctx, stopRenewing := context.WithCancel(ctx)
	defer stopRenewing()
	go e.renew(rctx, grant.ID, ttl, renewed)
	// The session does not end with ctx, so that a stopping node can still resign and revoke its
	// lease. The next candidate then does not have to wait for the lease to expire.
	sctx, endSession := context.WithCancel(context.Background())
	defer endSession()
	session, err := concurrency.NewSession(e.Client, concurrency.WithLease(grant.ID), concurrency.WithTTL(int(grant.TTL)), concurrency.WithContext(sctx))
	if err != nil {
		return err
	}
	defer func() {
		session.Orphan()
		// With a closed client the revocation would be retried until it timed out. Let the lease
		// expire instead.
		if e.Client.Ctx().Err() != nil {
			return
		}
		rctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if _, err := e.Client.Revoke(rctx, grant.ID); err != nil {
			log.Printf("kubernetes: revoke the lease of the VIPs: %v", err)
		}
	}()
	election := concurrency.NewElection(session, electionPrefix)
	campaign, unhealthy := context.WithCancel(ctx)
	defer unhealthy()
	go e.watchHealth(campaign, unhealthy)
	go e.StandDown.watch(campaign, unhealthy)
	if err := e.campaign(campaign, election); err != nil {
		return err
	}
	resign := func() {
		rctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if err := election.Resign(rctx); err != nil {
			log.Printf("kubernetes: resign from the VIP election: %v", err)
		}
	}
	// etcd keeps the lease for at least ttl after it received the last renewal, and so for at least
	// ttl after the node sent it. Unless a newer renewal succeeds, the node releases the VIPs
	// before then. No other node can take them while this one still has them.
	margin := min(releaseMargin, ttl/4)
	if !time.Now().Before(renewed.deadline(ttl, margin)) {
		resign()
		return errLeaseUnrenewed
	}
	fence := time.NewTimer(time.Until(renewed.deadline(ttl, margin)))
	defer fence.Stop()
	// handOff releases the VIPs while the lease still prevents other nodes from taking them, and
	// then resigns.
	handOff := func() {
		limit := time.Now().Add(ttl)
		_ = e.withdraw(context.Background(), releaseRetry, func() time.Time {
			if d := renewed.deadline(ttl, 0); d.Before(limit) {
				return d
			}
			return limit
		})
		resign()
	}
	// The node counts as the holder before it looks at the stand-down. A request to stand down that
	// comes now is then either seen here, or finds a holder and waits until it handed the VIPs off.
	e.Holding.Acquired()
	if campaign.Err() != nil || e.StandDown.active() {
		e.Holding.Released(nil)
		resign()
		return nil
	}
	if err := e.Addresses.Acquire(); err != nil {
		handOff()
		return err
	}
	log.Print("kubernetes: this node holds the VIPs")
	acquire := time.NewTicker(e.Interval)
	defer acquire.Stop()
	for {
		select {
		case <-session.Done():
			// The lease is gone, so another node may already lead.
			_ = e.withdraw(context.Background(), releaseRetry, time.Now)
			return errLeaseLost
		case <-campaign.Done():
			// The API server became unhealthy, the node stands down, or chalkd stops.
			handOff()
			return nil
		case <-renewed.notify:
			fence.Reset(time.Until(renewed.deadline(ttl, margin)))
		case <-fence.C:
			if d := time.Until(renewed.deadline(ttl, margin)); d > 0 {
				fence.Reset(d)
				continue
			}
			handOff()
			return errLeaseUnrenewed
		case <-acquire.C:
			if err := e.Addresses.Acquire(); err != nil {
				log.Printf("kubernetes: %v", err)
			}
		}
	}
}

// campaign campaigns until the node leads or ctx ends.
//
// If Campaign is cancelled while it waits, it resigns with the client's own context, which ends
// only when the client is closed. A connection that stays open but no longer answers would block it
// forever. If the resignation takes longer than cleanupTimeout, campaign therefore closes the
// client and lets the lease expire.
func (e *Election) campaign(ctx context.Context, election *concurrency.Election) error {
	returned := make(chan struct{})
	defer close(returned)
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-returned:
		case <-time.After(cleanupTimeout):
			log.Print("kubernetes: etcd does not answer the resignation from the VIP election; closing the connection")
			e.Close()
		}
	})
	defer stop()
	return election.Campaign(ctx, e.Name)
}

// renewals records when the last successful renewal of the lease was sent.
type renewals struct {
	mu   sync.Mutex
	last time.Time
	// notify gets a value after each successful renewal.
	notify chan struct{}
}

func (r *renewals) renewed(sent time.Time) {
	r.mu.Lock()
	r.last = sent
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

// deadline returns when the node must have released the VIPs if no other renewal succeeds.
func (r *renewals) deadline(ttl, margin time.Duration) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last.Add(ttl - margin)
}

// renew renews the lease until ctx ends, each time a third of its lifetime after the last
// successful renewal was sent. An attempt may take a sixth of the lifetime. A failed one is retried
// shortly after, so that a single stalled renewal does not make the node miss the deadline.
func (e *Election) renew(ctx context.Context, id clientv3.LeaseID, ttl time.Duration, r *renewals) {
	next := r.deadline(ttl/3, 0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		sent := time.Now()
		kctx, cancel := context.WithTimeout(ctx, ttl/6)
		resp, err := e.keepAliveOnce(kctx, id)
		cancel()
		if err == nil && resp.TTL > 0 {
			r.renewed(sent)
			next = sent.Add(ttl / 3)
		} else {
			next = time.Now().Add(ttl / 20)
		}
	}
}

// watchHealth calls unhealthy after enough health checks in a row failed, or when ctx ends.
func (e *Election) watchHealth(ctx context.Context, unhealthy func()) {
	defer unhealthy()
	failed := 0
	for failed < failures {
		select {
		case <-ctx.Done():
			return
		case <-time.After(e.Interval):
		}
		if e.Healthy(ctx) {
			failed = 0
		} else {
			failed++
		}
	}
	log.Print("kubernetes: the API server is not ready; leaving the VIP election")
}

// withdraw releases the VIPs. If their removal fails, it tries again every retry until ctx ends or
// deadline, if not nil, has passed. It returns the last error.
func (e *Election) withdraw(ctx context.Context, retry time.Duration, deadline func() time.Time) error {
	last := ""
	for {
		err := e.Addresses.Release()
		if e.Holding.Released(err) && err == nil {
			log.Print("kubernetes: this node released the VIPs")
		}
		if err == nil {
			return nil
		}
		if msg := err.Error(); msg != last {
			log.Printf("kubernetes: this node may still hold the VIPs: %v", err)
			last = msg
		}
		wait := retry
		if deadline != nil {
			wait = min(wait, time.Until(deadline()))
		}
		if wait <= 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// Ownership records whether the node has the VIPs. The zero value means that it does not.
type Ownership struct {
	mu   sync.Mutex
	held bool
	// failed is why the last removal of the VIPs failed. The node may then still have some of them.
	failed error
}

// Holds reports whether the node has the VIPs, is about to add them, or may still have some of them
// because their removal failed.
func (o *Ownership) Holds() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.held || o.failed != nil
}

// RemovalFailed returns why the last removal of the VIPs failed. The node may then still have some
// of them. It returns nil after they were removed and while the node leads with them.
func (o *Ownership) RemovalFailed() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.failed
}

// Acquired records that the node won the election and is about to add the VIPs.
func (o *Ownership) Acquired() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.held, o.failed = true, nil
}

// Released records that the VIPs were removed, or that their removal failed with err. It reports
// whether the node had them before.
func (o *Ownership) Released(err error) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	held := o.held
	o.held, o.failed = false, err
	return held
}

func (e *Election) keepAliveOnce(ctx context.Context, id clientv3.LeaseID) (*clientv3.LeaseKeepAliveResponse, error) {
	if e.keepAlive != nil {
		return e.keepAlive(ctx, id)
	}
	return e.Client.KeepAliveOnce(ctx, id)
}

// StandDown keeps a node out of the VIP election for a while, for example before its reboot. A node
// with the VIPs releases them and resigns, so that another node takes over while this one's API
// server still answers. After that time the node campaigns again. The zero value never stands down.
type StandDown struct {
	mu    sync.Mutex
	until time.Time
	// changed is closed and replaced when until changes.
	changed chan struct{}
}

// For keeps the node out of the election for d from now.
func (s *StandDown) For(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.change(time.Now().Add(d))
}

// End ends the stand-down before its time has passed. It reports whether the node stood down.
func (s *StandDown) End() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	stoodDown := time.Until(s.until) > 0
	s.change(time.Time{})
	return stoodDown
}

// change sets when the stand-down ends and wakes the election. The caller holds s.mu.
func (s *StandDown) change(until time.Time) {
	s.until = until
	if s.changed != nil {
		close(s.changed)
	}
	s.changed = make(chan struct{})
}

// state returns how much longer the node stands down, and a channel that is closed when that
// changes.
func (s *StandDown) state() (time.Duration, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return time.Until(s.until), s.changed
}

// active reports whether the node stands down now. A nil StandDown never does.
func (s *StandDown) active() bool {
	if s == nil {
		return false
	}
	left, _ := s.state()
	return left > 0
}

// wait waits until the node no longer stands down, because the time has passed, For shortened it or
// End ended it. It returns false if ctx ends first. With a nil StandDown it returns at once.
func (s *StandDown) wait(ctx context.Context) bool {
	if s == nil {
		return ctx.Err() == nil
	}
	for {
		left, changed := s.state()
		if left <= 0 {
			return true
		}
		log.Printf("kubernetes: this node stands down from the VIP election for %v", left.Round(time.Second))
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		case <-time.After(left):
		}
	}
}

// watch waits until the node stands down, then calls stand and returns. It also returns when ctx
// ends. With a nil StandDown it returns at once.
func (s *StandDown) watch(ctx context.Context, stand func()) {
	if s == nil {
		return
	}
	for {
		left, changed := s.state()
		if left > 0 {
			stand()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}
