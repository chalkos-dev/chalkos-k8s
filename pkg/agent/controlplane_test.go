package agent

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// noEtcd shortens the renewal's requests to the node's etcd member, for tests on a node without a
// running etcd, as right after a boot.
func noEtcd(k *side) {
	k.timing.EtcdTimeout = time.Second
	k.timing.EtcdStatusTimeout = time.Second
}

// renewLeaves renews n1's control-plane certificates once and reports whether new ones were issued.
func renewLeaves(t *testing.T, s *testNode) (bool, error) {
	t.Helper()
	apiServer := filepath.Join(s.k.state.PKI, kpki.FileAPIServer)
	before, err := os.ReadFile(apiServer)
	if err != nil {
		t.Fatal(err)
	}
	err = s.k.controlPlaneRenewal().Renew(context.Background(), time.Now())
	after, _ := os.ReadFile(apiServer)
	return !bytes.Equal(after, before), err
}

func restartReserved(t *testing.T, cli *etcd.Client) string {
	t.Helper()
	holder, err := cli.Reserved(context.Background(), etcdRestartKey)
	if err != nil {
		t.Fatal(err)
	}
	return holder
}

// A renewal restarts the node's etcd member only while etcd keeps its quorum without it. It also
// reserves the restart, so that the other control planes and the rollout's etcd-quorum gate count
// the member as down.
func TestControlPlaneRenewalKeepsEtcdQuorum(t *testing.T) {
	t.Parallel()
	s, cli, _ := memberNode(t, "cp2", "cp3")
	if renewed, err := renewLeaves(t, s); err != nil || !renewed {
		t.Fatalf("renewal with three healthy voters: renewed %v, %v", renewed, err)
	}
	if got := restartReserved(t, cli); got != "n1" {
		t.Errorf("restart reserved by %q, want n1", got)
	}
	// A second renewal goes ahead while the node's own reservation lasts.
	if renewed, err := renewLeaves(t, s); err != nil || !renewed {
		t.Errorf("renewal again: renewed %v, %v", renewed, err)
	}
	st, err := agentOf(s).EtcdState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range st.Members {
		if down := m.Unhealthy != ""; down != (m.Name == "n1") {
			t.Errorf("member %s unhealthy %q while n1 restarts", m.Name, m.Unhealthy)
		}
	}
}

// While another control plane restarts its etcd member for a renewal, the node holds back its own.
func TestControlPlaneRenewalWaitsForAnotherRestart(t *testing.T) {
	t.Parallel()
	s, cli, _ := memberNode(t, "cp2", "cp3")
	if holder, err := cli.Reserve(context.Background(), etcdRestartKey, "cp2", etcdRestartTTL); err != nil || holder != "cp2" {
		t.Fatalf("reserve for cp2: %q, %v", holder, err)
	}
	renewed, err := renewLeaves(t, s)
	if err == nil || !strings.Contains(err.Error(), "waiting for etcd's quorum") || renewed {
		t.Errorf("renewal while cp2 restarts: renewed %v, %v", renewed, err)
	}
	if got := restartReserved(t, cli); got != "cp2" {
		t.Errorf("restart reserved by %q, want cp2", got)
	}
}

// The node waits while the other voters have no healthy quorum. A single member renews.
func TestControlPlaneRenewalWaitsForQuorum(t *testing.T) {
	t.Parallel()
	s, cli, members := memberNode(t, "cp2", "cp3")
	stoppedMember(s)
	members["cp3"].Stop()
	renewed, err := renewLeaves(t, s)
	if err == nil || !strings.Contains(err.Error(), "without n1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs") || renewed {
		t.Errorf("renewal while cp3 is down: renewed %v, %v", renewed, err)
	}
	if got := restartReserved(t, cli); got != "" {
		t.Errorf("restart reserved by %q while the renewal waits", got)
	}

	single, _, _ := memberNode(t)
	if renewed, err := renewLeaves(t, single); err != nil || !renewed {
		t.Errorf("renewal of etcd's only member: renewed %v, %v", renewed, err)
	}
}

// A node whose etcd member does not run, as right after a boot, renders its stale static pods.
// Restarting that member costs the quorum nothing.
func TestControlPlaneRenewalWithoutOwnEtcd(t *testing.T) {
	t.Parallel()
	s, _, members := memberNode(t, "cp2", "cp3")
	members["n1"].Stop()
	noEtcd(s.k)
	rendered := staleStaticPod(t, s.k.state)
	if renewed, err := renewLeaves(t, s); err != nil || renewed {
		t.Errorf("renewal of stale static pods: renewed %v, %v; want rendered only", renewed, err)
	}
	if got := readFile(t, filepath.Join(s.k.state.Manifests(), "kube-apiserver.json")); got != rendered {
		t.Error("the renewal did not render the stale static pod")
	}
}

// A renewal that is retried while the node holds the reservation takes it again for the full time.
func TestControlPlaneRenewalRenewsItsReservation(t *testing.T) {
	t.Parallel()
	s, cli, _ := memberNode(t, "cp2", "cp3")
	ctx := context.Background()
	if holder, err := cli.Reserve(ctx, etcdRestartKey, "n1", 10*time.Second); err != nil || holder != "n1" {
		t.Fatalf("reserve for n1: %q, %v", holder, err)
	}
	if renewed, err := renewLeaves(t, s); err != nil || !renewed {
		t.Fatalf("renewal while n1 holds the reservation: renewed %v, %v", renewed, err)
	}
	resp, err := cli.Get(ctx, etcdRestartKey)
	if err != nil || len(resp.Kvs) != 1 || string(resp.Kvs[0].Value) != "n1" {
		t.Fatalf("reservation %v, %v", resp, err)
	}
	ttl, err := cli.TimeToLive(ctx, clientv3.LeaseID(resp.Kvs[0].Lease))
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Duration(ttl.TTL) * time.Second; left <= time.Minute {
		t.Errorf("the reservation lasts %v more, want about %v", left, etcdRestartTTL)
	}
}

// A node waits when its etcd member answers but cannot list the members, as without a quorum.
func TestControlPlaneRenewalWaitsForMembers(t *testing.T) {
	t.Parallel()
	s, _, members := memberNode(t, "cp2", "cp3")
	members["cp2"].Stop()
	members["cp3"].Stop()
	noEtcd(s.k)
	renewed, err := renewLeaves(t, s)
	if err == nil || !strings.Contains(err.Error(), "waiting for etcd's quorum: list etcd's members") || renewed {
		t.Errorf("renewal while etcd has no quorum: renewed %v, %v", renewed, err)
	}
}

// A cluster of fewer than three voters loses its quorum with any member. A renewal there restarts
// the member without a reservation, so a reservation cannot hold it back.
func TestControlPlaneRenewalOfTwoVoters(t *testing.T) {
	t.Parallel()
	s, cli, _ := memberNode(t, "cp2")
	if renewed, err := renewLeaves(t, s); err != nil || !renewed {
		t.Errorf("renewal with two voters: renewed %v, %v", renewed, err)
	}
	if got := restartReserved(t, cli); got != "" {
		t.Errorf("restart reserved by %q with two voters", got)
	}
}

// reservations is a fake restart reservation that returns the errors it was given.
type reservations struct {
	readErr, writeErr error
	holder            string
	written           bool
}

func (r *reservations) Reserved(context.Context, string) (string, error) {
	return r.holder, r.readErr
}

func (r *reservations) ReserveLease(_ context.Context, _, value string, _ time.Duration, _ string) (string, int64, error) {
	r.written = true
	if r.writeErr != nil {
		return "", 0, r.writeErr
	}
	return cmp.Or(r.holder, value), 1, nil
}

func voterMembers(names ...string) []etcd.Member {
	var members []etcd.Member
	for i, n := range names {
		members = append(members, etcd.Member{ID: uint64(i + 1), Name: n})
	}
	return members
}

// A reservation that cannot be read holds a restart back, because another member that is restarting
// for a renewal might be counted as healthy. A reservation that cannot be written holds back only a
// cluster of three voters or more.
func TestReserveEtcdRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	down := errors.New("etcdserver: request timed out")
	r := &reservations{readErr: down}
	_, err := reserveEtcdRestart(ctx, r, voterMembers("cp2", "cp3", "n1"), nil, "n1", etcdRestartTTL, "")
	if err == nil || err.Error() != "waiting for etcd's quorum: cannot read etcd's restart reservation: etcdserver: request timed out" || r.written {
		t.Errorf("restart with an unreadable reservation: %v, reserved %v", err, r.written)
	}
	r = &reservations{writeErr: down}
	if _, err := reserveEtcdRestart(ctx, r, voterMembers("cp2", "cp3", "n1"), nil, "n1", etcdRestartTTL, ""); !errors.Is(err, down) {
		t.Errorf("restart of three voters with an unwritable reservation: %v", err)
	}
	for _, voters := range [][]etcd.Member{voterMembers("n1"), voterMembers("cp2", "n1")} {
		r = &reservations{readErr: down, writeErr: down}
		if _, err := reserveEtcdRestart(ctx, r, voters, nil, "n1", etcdRestartTTL, ""); err != nil || r.written {
			t.Errorf("restart of %d voters without the reservation: %v, reserved %v", len(voters), err, r.written)
		}
	}
	// A learner joins first, however many voters there are.
	learner := append(voterMembers("cp2", "n1"), etcd.Member{ID: 9, Name: "cp3", Learner: true})
	if _, err := reserveEtcdRestart(ctx, &reservations{}, learner, nil, "n1", etcdRestartTTL, ""); err == nil || !strings.Contains(err.Error(), "is a learner yet") {
		t.Errorf("restart beside a learner: %v", err)
	}
}
