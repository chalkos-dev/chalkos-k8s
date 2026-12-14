// Package vip holds the cluster's virtual IPs on one control plane: the node that leads an etcd
// election adds them to an interface, so traffic for them reaches it, and removes them when it
// stops leading. In l2 mode it announces them to its neighbours on the link; in routed mode a
// routing daemon on the node announces them.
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

// electionPrefix is the etcd key prefix of the election whose leader holds the VIPs.
const electionPrefix = "/chalkos/vip"

// cleanupTimeout bounds resigning from the election and revoking its lease, which run also while
// the election stops.
const cleanupTimeout = 3 * time.Second

// The defaults chalkd gives an Election's TTL and Interval.
const (
	DefaultTTL      = 10
	DefaultInterval = 2 * time.Second
)

// releaseMargin is how long before etcd may let the lease expire the node releases the VIPs, at
// most a quarter of the lease's lifetime.
const releaseMargin = 2 * time.Second

// failures is how many health checks in a row fail before the node resigns.
const failures = 3

// releaseRetry is the time between two attempts to remove the VIPs while the node still leads.
const releaseRetry = 250 * time.Millisecond

// ErrEtcdStalled means etcd did not answer the resignation from a cancelled campaign in time, and
// the election's client was closed.
var ErrEtcdStalled = errors.New("etcd did not answer the resignation from the VIP election")

// Holder holds the node's virtual IPs.
type Holder interface {
	// Acquire adds the addresses to the node and, in l2 mode, announces them; again, it adds
	// what went missing and announces only that.
	Acquire() error
	// Release removes the addresses from the node and looks whether they are gone; an error
	// means the node may still have some of them.
	Release() error
}

// Election holds the VIPs on this node while it leads the etcd election, which it campaigns in
// only while its API server is healthy.
type Election struct {
	// Client reaches etcd. The election owns it: Close closes it, and so does a campaign that
	// stalled.
	Client *clientv3.Client
	// Name is the node's name, the leader's value in the election.
	Name string
	// Healthy reports whether the node's API server is ready.
	Healthy   func(ctx context.Context) bool
	Addresses Holder
	// TTL is the lease's lifetime in seconds: how long the VIPs stay unheld after their holder
	// failed.
	TTL int
	// Interval is the time between two health checks, and between two announcements.
	Interval time.Duration
	// Holding tells whether the node holds the VIPs.
	Holding *Ownership
	// StandDown keeps the node out of the election while it is set; nil never does.
	StandDown *StandDown
	// keepAlive renews the lease once; nil means the client's KeepAliveOnce.
	keepAlive func(context.Context, clientv3.LeaseID) (*clientv3.LeaseKeepAliveResponse, error)
	// closed closes the client once, when its campaign stalled or the election ended.
	closed sync.Once
}

// Close closes the client; again, it does nothing.
func (e *Election) Close() {
	e.closed.Do(func() { e.Client.Close() })
}

// Run takes part in the election until ctx ends or its client was closed, and leaves the VIPs
// released. It campaigns only once the node has none of them: a chalkd that stopped without
// releasing them leaves them behind, and a removal that failed while the node led leaves them
// after it resigned.
func (e *Election) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if e.withdraw(ctx, e.Interval, nil) != nil || !e.StandDown.wait(ctx) || !e.waitHealthy(ctx) {
			break
		}
		err := e.lead(ctx)
		if ctx.Err() == nil && e.Client.Ctx().Err() != nil {
			// The election starts again with a new connection.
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

// waitHealthy waits until the API server is ready; false when ctx ended first.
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

// errLeaseLost means etcd no longer kept the lease that made the node the VIPs' holder.
var errLeaseLost = errors.New("lost the lease of the VIPs")

// errLeaseUnrenewed means the node could not renew the lease in time: etcd may let it expire
// and another node take the VIPs.
var errLeaseUnrenewed = errors.New("could not renew the lease of the VIPs in time")

// lead campaigns with a new lease and holds the VIPs while the node leads. It stops when the API
// server turned unhealthy, the lease was lost or could not be renewed in time, or ctx ended, and
// releases the VIPs before it resigns: while their removal fails, it tries again until etcd may
// let the lease expire, at most the lease's lifetime, and resigns then, leaving Run to try on.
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
	// The session outlives ctx, so a stopping node still resigns and revokes its lease, and the
	// next candidate need not wait for the lease to expire.
	sctx, endSession := context.WithCancel(context.Background())
	defer endSession()
	session, err := concurrency.NewSession(e.Client, concurrency.WithLease(grant.ID), concurrency.WithTTL(int(grant.TTL)), concurrency.WithContext(sctx))
	if err != nil {
		return err
	}
	defer func() {
		session.Orphan()
		// A closed client would retry the revocation until it timed out; the lease expires.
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
	// etcd keeps the lease at least ttl after it received the last renewal, so at least ttl after
	// its request was sent: the node releases the VIPs before then unless a newer renewal
	// succeeded, so no other node takes them while it still holds them.
	margin := min(releaseMargin, ttl/4)
	if !time.Now().Before(renewed.deadline(ttl, margin)) {
		resign()
		return errLeaseUnrenewed
	}
	fence := time.NewTimer(time.Until(renewed.deadline(ttl, margin)))
	defer fence.Stop()
	// handOff releases the VIPs while the lease still makes the node their only holder, then
	// resigns.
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
	if err := e.Addresses.Acquire(); err != nil {
		handOff()
		return err
	}
	e.Holding.Acquired()
	log.Print("kubernetes: this node holds the VIPs")
	acquire := time.NewTicker(e.Interval)
	defer acquire.Stop()
	for {
		select {
		case <-session.Done():
			// The lease is gone: another node may lead already.
			_ = e.withdraw(context.Background(), releaseRetry, time.Now)
			return errLeaseLost
		case <-campaign.Done():
			// The API server turned unhealthy, the node stands down, or chalkd stops.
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

// campaign campaigns until the node leads or ctx ends. Campaign cancelled while it waits resigns
// with the client's own context, which ends only when the client is closed: a connection that
// stays open but no longer answers would block it forever. The client is closed when that
// resignation takes longer than cleanupTimeout, and the lease is left to expire.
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

// renewals holds when the request of the newest successful renewal of the lease was sent.
type renewals struct {
	mu   sync.Mutex
	last time.Time
	// notify receives a value after each successful renewal.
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

// deadline is when the node must have released the VIPs without another renewal.
func (r *renewals) deadline(ttl, margin time.Duration) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last.Add(ttl - margin)
}

// renew renews the lease a third of its lifetime after the last renewal was sent until ctx
// ends. Each attempt gets a sixth of the lifetime; a failed one is retried shortly after, so a
// single stalled renewal does not let the deadline pass.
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

// watchHealth calls unhealthy once enough health checks in a row failed, or ctx ended.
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

// withdraw releases the VIPs, trying again every retry while their removal fails, until ctx
// ends or deadline, if not nil, passed; it returns the last failure.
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

// Ownership tells whether the node holds the VIPs. The zero value holds none.
type Ownership struct {
	mu   sync.Mutex
	held bool
	// failed is why the last removal of the VIPs failed: the node may still have some of them.
	failed error
}

// Holds reports whether the node holds the VIPs, or may still have some of them because their
// removal failed.
func (o *Ownership) Holds() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.held || o.failed != nil
}

// RemovalFailed is why the last removal of the VIPs failed, after which the node may still have
// some of them; nil once they were removed, or while the node holds them.
func (o *Ownership) RemovalFailed() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.failed
}

// Acquired records that the node added the VIPs.
func (o *Ownership) Acquired() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.held, o.failed = true, nil
}

// Released records a removal of the VIPs that failed with err, or succeeded; it reports whether
// the node held them before.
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

// StandDown keeps a node out of the VIP election for a while, as before its reboot: a node that
// holds the VIPs releases them and resigns, so another takes them over while its API server still
// answers, and the node campaigns again once the time passed. The zero value stands down never.
type StandDown struct {
	mu    sync.Mutex
	until time.Time
	// changed is closed when until changes, and replaced.
	changed chan struct{}
}

// For keeps the node out of the election for d from now.
func (s *StandDown) For(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.until = time.Now().Add(d)
	if s.changed != nil {
		close(s.changed)
	}
	s.changed = make(chan struct{})
}

// state returns how much longer the node stands down and a channel closed when that changes.
func (s *StandDown) state() (time.Duration, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return time.Until(s.until), s.changed
}

// wait waits until the node no longer stands down, as when its time passed or For shortened it;
// false when ctx ended first. A nil StandDown
// returns at once.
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

// watch calls stand once the node stands down and returns, or returns when ctx ends. A nil
// StandDown returns at once.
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
