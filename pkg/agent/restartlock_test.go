package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// An operator sees who holds etcd's restart reservation, since when, for how long and on which
// lease, and deletes it by naming the holder, also when the holder is gone; a reservation of
// another holder or lease than the one named stays.
func TestRestartLock(t *testing.T) {
	t.Parallel()
	s, cli, members := memberNode(t, "cp2", "cp3")
	a := agentOf(s)
	ctx := context.Background()
	if l, err := a.RestartLock(ctx); err != nil || l != (RestartLock{}) {
		t.Errorf("RestartLock() of none = %+v, %v", l, err)
	}
	before := time.Now().Add(-time.Second)
	if res, err := a.ReserveRestart(ctx, "cp2"); err != nil || !res.Reserved {
		t.Fatalf("reserve cp2's reboot: %+v, %v", res, err)
	}
	// cp2 never comes back.
	members["cp2"].Stop()
	l, err := a.RestartLock(ctx)
	if err != nil || l.Holder != "cp2" || l.Lease != "30m0s" || l.Since.Before(before.Truncate(time.Second)) || l.Since.After(time.Now()) {
		t.Errorf("RestartLock() = %+v, %v; want cp2's of 30m0s since about now", l, err)
	}
	if ttl, err := time.ParseDuration(l.TTL); err != nil || ttl <= 29*time.Minute || ttl > rebootRestartTTL {
		t.Errorf("RestartLock() TTL %q, %v", l.TTL, err)
	}
	if _, err := a.RestartUnlock(ctx, RestartUnlockArgs{}); !refused(err, ReasonOtherHolder) {
		t.Errorf("RestartUnlock() without a holder: %v", err)
	}
	if _, err := a.RestartUnlock(ctx, RestartUnlockArgs{Holder: "cp3"}); !refused(err, ReasonOtherHolder) || !strings.Contains(err.Error(), "cp2 holds etcd's restart reservation, not cp3") {
		t.Errorf("RestartUnlock(cp3) of cp2's: %v", err)
	}
	if _, err := a.RestartUnlock(ctx, RestartUnlockArgs{Holder: "cp2", Lease: "1"}); !refused(err, ReasonOtherHolder) {
		t.Errorf("RestartUnlock(cp2) on another lease: %v", err)
	}
	if got := restartReserved(t, cli); got != "cp2" {
		t.Fatalf("restart reserved by %q after refused unlocks, want cp2", got)
	}
	if u, err := a.RestartUnlock(ctx, RestartUnlockArgs{Holder: "cp2", Lease: l.LeaseID}); err != nil || u != (RestartUnlocked{Deleted: true, Holder: "cp2"}) {
		t.Errorf("RestartUnlock(cp2) = %+v, %v; want cp2's deleted", u, err)
	}
	if got := restartReserved(t, cli); got != "" {
		t.Errorf("restart reserved by %q after the unlock", got)
	}
	if u, err := a.RestartUnlock(ctx, RestartUnlockArgs{Holder: "cp2"}); err != nil || u != (RestartUnlocked{}) {
		t.Errorf("RestartUnlock(cp2) of none = %+v, %v", u, err)
	}
}

// A node that is no etcd member refuses, as etcd-members does.
func TestRestartLockOfWorker(t *testing.T) {
	t.Parallel()
	a := agentOf(kubernetesNode(t, k8s.KindWorker, true))
	if _, err := a.RestartLock(context.Background()); !refused(err, ReasonNotControlPlane) {
		t.Errorf("RestartLock() on a worker: %v", err)
	}
	if _, err := a.RestartUnlock(context.Background(), RestartUnlockArgs{Holder: "cp2"}); !refused(err, ReasonNotControlPlane) {
		t.Errorf("RestartUnlock() on a worker: %v", err)
	}
}

// While a renewal of the holder's certificates may still restart its member, an unlock that names
// the reservation's lease is refused. Without a lease it deletes the reservation all the same, for
// a holder that was lost.
func TestRestartUnlockDuringRenewal(t *testing.T) {
	t.Parallel()
	s, cli, _ := memberNode(t, "cp2", "cp3")
	a := agentOf(s)
	ctx := context.Background()
	if res, err := a.ReserveRestart(ctx, "n1"); err != nil || !res.Reserved {
		t.Fatalf("reserve the restart of n1's delivery: %+v, %v", res, err)
	}
	l, err := a.RestartLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if renewed, err := renewLeaves(t, s); err != nil || !renewed {
		t.Fatalf("renewal: renewed %v, %v", renewed, err)
	}
	if _, err := a.RestartUnlock(ctx, RestartUnlockArgs{Holder: "n1", Lease: l.LeaseID}); !refused(err, ReasonOtherHolder) || !strings.Contains(err.Error(), "n1 is renewing its certificates") {
		t.Errorf("RestartUnlock(n1) during its renewal: %v", err)
	}
	if got := restartReserved(t, cli); got != "n1" {
		t.Errorf("restart reserved by %q after the refused unlock, want n1", got)
	}
	if u, err := a.RestartUnlock(ctx, RestartUnlockArgs{Holder: "n1"}); err != nil || !u.Deleted {
		t.Errorf("RestartUnlock(n1) without a lease = %+v, %v", u, err)
	}
}
