package etcd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd/etcdtest"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// joinAsLearner adds the node as a learner unless one of the members is already its own, like a
// joining control plane.
func joinAsLearner(ctx context.Context, cli *Client, name, peerURL string, resume bool) (Member, string, error) {
	list, err := cli.Members(ctx)
	if err != nil {
		return Member{}, "", err
	}
	own, ok, err := Own(list, name, peerURL, resume)
	if err != nil || ok {
		return own, InitialCluster(list, own.ID, name), err
	}
	return cli.AddLearner(ctx, name, peerURL)
}

func dial(t *testing.T, ca pki.CertKey, members ...*etcdtest.Member) *Client {
	t.Helper()
	var endpoints []string
	for _, m := range members {
		endpoints = append(endpoints, m.ClientURL)
	}
	cli, err := Dial(endpoints, etcdtest.ClientTLS(t, ca))
	if err != nil {
		t.Fatal(err)
	}
	// etcd refuses to change its members for some seconds after one joined. Retry soon.
	cli.RetryInterval = 50 * time.Millisecond
	t.Cleanup(func() { cli.Close() })
	return cli
}

func members(t *testing.T, cli *Client) []Member {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := cli.Members(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A write over a connection that stays open but no longer answers fails once the client dropped the
// connection after an unanswered ping. This also works for a write without a deadline.
func TestDialDropsStalledConnection(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp0")
	proxy := etcdtest.NewProxy(t, m.ClientURL, 0)
	cli, err := Dial([]string{proxy.URL}, etcdtest.ClientTLS(t, ca))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_, err = cli.Put(ctx, "/key", "before")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	proxy.Pause()
	failed := make(chan error, 1)
	go func() {
		_, err := cli.Put(context.Background(), "/key", "stalled")
		failed <- err
	}()
	select {
	case err := <-failed:
		if err == nil {
			t.Error("a write over a stalled connection succeeded")
		}
	case <-time.After(time.Minute):
		// Unblock the write, so it does not outlive the test.
		cli.Close()
		t.Fatal("a write over a stalled connection did not fail")
	}
}

// A node joins as a learner, starts its member with the initial cluster it was given, and is
// promoted once it has caught up.
func TestJoinAndPromote(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	peerURL := etcdtest.PeerURL(t)
	added, initial, err := joinAsLearner(ctx, cli, "m2", peerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	if !added.Learner || added.Name != "" {
		t.Errorf("added %+v, want a learner that has not started", added)
	}
	if want := strings.Join(slices.Sorted(slices.Values([]string{"m1=" + m1.PeerURL, "m2=" + peerURL})), ","); initial != want {
		t.Errorf("initial cluster %q, want %q", initial, want)
	}
	if unhealthy := cli.Health(ctx, members(t, cli)); unhealthy[added.ID] == nil || len(unhealthy) != 1 {
		t.Errorf("unhealthy = %v, want the learner that has not started", unhealthy)
	}

	m2 := etcdtest.StartExisting(t, ca, "m2", peerURL, initial)
	if err := cli.Promote(ctx, added.ID, 100*time.Millisecond, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	// The leader commits the promotion before m2 applies it, and a learner refuses to list the
	// members. Ask m2 until it answers as a voter.
	m2cli := dial(t, ca, m2)
	var list []Member
	testwait.Eventually(t, "m2 to apply its promotion", func() bool {
		l, err := m2cli.Members(ctx)
		list = l
		return err == nil
	})
	if len(list) != 2 || list[0].Name != "m1" || list[1].Name != "m2" || list[0].Learner || list[1].Learner {
		t.Errorf("members %+v, want voters m1 and m2", list)
	}
	if unhealthy := cli.Health(ctx, list); len(unhealthy) != 0 {
		t.Errorf("unhealthy = %v", unhealthy)
	}
	// A member that does not answer is unhealthy once its status timeout passed.
	silent := Member{ID: 7, Name: "silent", ClientURLs: []string{etcdtest.Silent(t)}}
	short := &Client{Client: cli.Client, StatusTimeout: 500 * time.Millisecond}
	start := time.Now()
	if unhealthy := short.Health(ctx, []Member{silent}); unhealthy[7] == nil || time.Since(start) > 3*time.Second {
		t.Errorf("unhealthy = %v after %v, want the silent member after half a second", unhealthy, time.Since(start))
	}
	// Promoting a voter changes nothing.
	if err := cli.Promote(ctx, added.ID, 100*time.Millisecond, 10*time.Second); err != nil {
		t.Errorf("promote a voter: %v", err)
	}
}

// A node that remembers adding itself continues with its member. A node that does not finds a stale
// member and stops.
func TestJoinResumesOrFindsStaleMember(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	peerURL := etcdtest.PeerURL(t)
	added, initial, err := joinAsLearner(ctx, cli, "m2", peerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	// The member has not started yet, so it has only the peer URL and no name.
	again, againInitial, err := joinAsLearner(ctx, cli, "m2", peerURL, true)
	if err != nil || again.ID != added.ID || againInitial != initial {
		t.Errorf("resume before the start: %+v, %q, %v", again, againInitial, err)
	}
	if len(members(t, cli)) != 2 {
		t.Error("resuming added another member")
	}
	var stale *StaleMemberError
	if _, _, err := joinAsLearner(ctx, cli, "m2", peerURL, false); !errors.As(err, &stale) || stale.Member.ID != added.ID {
		t.Errorf("join without resume: %v, want the stale member", err)
	}

	etcdtest.StartExisting(t, ca, "m2", peerURL, initial)
	// The member has started and has the node's name.
	if again, _, err := joinAsLearner(ctx, cli, "m2", peerURL, true); err != nil || again.ID != added.ID {
		t.Errorf("resume after the start: %+v, %v", again, err)
	}
	if err := cli.Promote(ctx, added.ID, 100*time.Millisecond, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	// A reinstalled node remembers nothing and finds its old member.
	_, _, err = joinAsLearner(ctx, cli, "m2", peerURL, false)
	if !errors.As(err, &stale) || stale.Member.Name != "m2" || err.Error() != "etcd has a member m2 already" {
		t.Errorf("reinstalled node: %v, want the stale member m2", err)
	}
	// A member with the same name at another address is never the node's own.
	if _, _, err := joinAsLearner(ctx, cli, "m2", etcdtest.PeerURL(t), true); !errors.As(err, &stale) {
		t.Errorf("same name, other peer URL: %v, want the stale member", err)
	}
	// A member with another name at the node's address is not its own either.
	if _, _, err := joinAsLearner(ctx, cli, "m3", peerURL, true); !errors.As(err, &stale) {
		t.Errorf("other name, same peer URL: %v, want the stale member", err)
	}
}

func TestOwn(t *testing.T) {
	const peer = "https://10.0.0.12:2380"
	started := Member{ID: 2, Name: "cp2", PeerURLs: []string{peer}}
	added := Member{ID: 2, PeerURLs: []string{peer}}
	other := Member{ID: 1, Name: "cp1", PeerURLs: []string{"https://10.0.0.11:2380"}}
	for name, tc := range map[string]struct {
		members []Member
		resume  bool
		own     bool
		stale   bool
	}{
		"new":                        {[]Member{other}, false, false, false},
		"resume without a member":    {[]Member{other}, true, false, false},
		"resume an added member":     {[]Member{other, added}, true, true, false},
		"resume a started member":    {[]Member{other, started}, true, true, false},
		"added member, no memory":    {[]Member{other, added}, false, false, true},
		"started member, no memory":  {[]Member{other, started}, false, false, true},
		"name at another peer URL":   {[]Member{other, {ID: 3, Name: "cp2", PeerURLs: []string{"https://10.0.0.22:2380"}}}, true, false, true},
		"another name at my address": {[]Member{other, {ID: 3, Name: "cp9", PeerURLs: []string{peer}}}, true, false, true},
	} {
		m, ok, err := Own(tc.members, "cp2", peer, tc.resume)
		var stale *StaleMemberError
		if ok != tc.own || errors.As(err, &stale) != tc.stale || (ok && m.ID != 2) {
			t.Errorf("%s: Own() = %+v, %v, %v", name, m, ok, err)
		}
	}
}

func TestCheckQuorum(t *testing.T) {
	voters := []Member{{ID: 1, Name: "cp1"}, {ID: 2, Name: "cp2"}, {ID: 3, Name: "cp3"}}
	withLearner := append(slices.Clone(voters), Member{ID: 4, Name: "cp4", Learner: true})
	down := func(ids ...uint64) map[uint64]error {
		m := map[uint64]error{}
		for _, id := range ids {
			m[id] = errors.New("down")
		}
		return m
	}
	for name, tc := range map[string]struct {
		members   []Member
		unhealthy map[uint64]error
		remove    uint64
		ok        bool
	}{
		"healthy voter of three":            {voters, nil, 3, true},
		"the down voter of three":           {voters, down(3), 3, true},
		"a healthy voter while one is down": {voters, down(3), 2, false},
		"a learner":                         {withLearner, down(1, 2, 3, 4), 4, true},
		"the last voter":                    {voters[:1], nil, 1, false},
		"one of two":                        {voters[:2], nil, 2, true},
		"unknown member":                    {voters, nil, 9, false},
	} {
		err := CheckQuorum(tc.members, tc.unhealthy, tc.remove)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	err := CheckQuorum(voters, down(3), 2)
	if _, ok := errors.AsType[*QuorumError](err); !ok || err.Error() != "without cp2 etcd has 2 voters, 1 healthy, fewer than the 2 a quorum needs" {
		t.Errorf("err = %v", err)
	}
	if got := (&QuorumError{Member: Member{Name: "cp2"}, Voters: 1, Quorum: 1}).Error(); got != "without cp2 etcd has 1 voter, 0 healthy, fewer than the 1 a quorum needs" {
		t.Errorf("one voter: %s", got)
	}
}

// join adds a voter with the name to the cluster that cli is connected to.
func join(t *testing.T, ctx context.Context, cli *Client, ca pki.CertKey, name string) *etcdtest.Member {
	t.Helper()
	peerURL := etcdtest.PeerURL(t)
	var added Member
	var initial string
	// etcd adds no member while the one it just promoted is still out of touch with the others.
	err := poll.UntilDone(ctx, "the learner", 100*time.Millisecond, func(ctx context.Context) (err error) {
		added, initial, err = joinAsLearner(ctx, cli, name, peerURL, false)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	m := etcdtest.StartExisting(t, ca, name, peerURL, initial)
	if err := cli.Promote(ctx, added.ID, 100*time.Millisecond, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRemove(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m1)
	// There are three joins and four removals, and each may have to wait until etcd counts on its
	// members again.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	join(t, ctx, cli, ca, "m2")
	m3 := join(t, ctx, cli, ca, "m3")

	m3.Stop()
	list := members(t, cli)
	m2, _ := Find(list, "m2")
	down, _ := Find(list, "m3")
	// Without m2, only m1 and the stopped m3 would remain: one healthy voter of two.
	var quorum *QuorumError
	if err := cli.Remove(ctx, m2.ID, false, ""); !errors.As(err, &quorum) {
		t.Errorf("remove m2 while m3 is down: %v, want a quorum error", err)
	}
	if len(members(t, cli)) != 3 {
		t.Error("a refused removal removed a member")
	}
	// Removing the stopped member leaves two healthy voters.
	if err := cli.Remove(ctx, down.ID, false, ""); err != nil {
		t.Fatalf("remove the stopped m3: %v", err)
	}
	if list := members(t, cli); len(list) != 2 || slices.ContainsFunc(list, func(m Member) bool { return m.Name == "m3" }) {
		t.Errorf("members %+v, want m1 and m2", list)
	}

	// A member that just joined can be removed too, once etcd counts on the others.
	m4 := join(t, ctx, cli, ca, "m4")
	list = members(t, cli)
	fresh, err := Find(list, m4.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Remove(ctx, fresh.ID, false, ""); err != nil {
		t.Errorf("remove the member that just joined: %v", err)
	}

	// A learner that never started can be removed at any time.
	learner, _, err := joinAsLearner(ctx, cli, "m5", etcdtest.PeerURL(t), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Remove(ctx, learner.ID, false, ""); err != nil {
		t.Errorf("remove the learner: %v", err)
	}
}

// Find accepts a member's name, or its ID in hex. The ID may have leading zeros, as etcdctl prints
// it with %016x, or none, as with %x.
func TestFind(t *testing.T) {
	list := []Member{{ID: 0xabc, Name: "cp1"}, {ID: 0xdef}, {ID: 0x0bcdef0123456789, Name: "cp2"}}
	for query, want := range map[string]uint64{
		"cp1": 0xabc, "abc": 0xabc, "DEF": 0xdef,
		"bcdef0123456789": 0x0bcdef0123456789, "0bcdef0123456789": 0x0bcdef0123456789,
	} {
		if m, err := Find(list, query); err != nil || m.ID != want {
			t.Errorf("Find(%q) = %+v, %v", query, m, err)
		}
	}
	if _, err := Find(list, "cp9"); err == nil {
		t.Error("found cp9")
	}
}

// Endpoints of one cluster are accepted. Endpoints of two clusters, as after two separate
// bootstraps, are refused. Endpoints that do not answer are left out.
func TestOneCluster(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m2 := join(t, ctx, cli, ca, "m2")
	other := etcdtest.StartNew(t, ca, "other")
	silent := etcdtest.Silent(t)

	// The deadline is long enough for the members even on a busy machine. The silent endpoint holds
	// up each call until its deadline, so the two calls run at the same time.
	var answered []string
	var err, splitErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		defer scancel()
		answered, err = cli.OneCluster(sctx, []string{m1.ClientURL, m2.ClientURL, silent})
	})
	wg.Go(func() {
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		defer scancel()
		_, splitErr = cli.OneCluster(sctx, []string{m1.ClientURL, other.ClientURL, silent})
	})
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{m1.ClientURL, m2.ClientURL}; !slices.Equal(answered, want) {
		t.Errorf("answered %v, want %v", answered, want)
	}

	err = splitErr
	var split *SplitError
	if !errors.As(err, &split) || !strings.HasPrefix(err.Error(), "the endpoints belong to different etcd clusters (") ||
		!strings.HasSuffix(err.Error(), "); two nodes were bootstrapped separately") ||
		!strings.Contains(err.Error(), m1.ClientURL) || !strings.Contains(err.Error(), other.ClientURL) {
		t.Errorf("err = %v, want the split", err)
	}

	start := time.Now()
	sctx, scancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer scancel()
	if _, err := cli.OneCluster(sctx, []string{silent}); err == nil || errors.As(err, &split) {
		t.Errorf("err = %v, want no endpoint answering", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("OneCluster took %v without an answer", d)
	}
}

// Promoting a removed learner fails at once.
func TestPromoteRemovedLearner(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	added, _, err := cli.AddLearner(ctx, "m2", etcdtest.PeerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Remove(ctx, added.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	if err := cli.Promote(ctx, added.ID, 100*time.Millisecond, 10*time.Second); !errors.Is(err, ErrMemberRemoved) {
		t.Errorf("err = %v, want ErrMemberRemoved", err)
	}
}

// Local returns the member that answers at an endpoint.
func TestLocal(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartAdvertising(t, ca, "m1", "https://192.0.2.1:2380")
	cli := dial(t, ca, m1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	self, members, err := cli.Local(ctx, m1.ClientURL)
	if err != nil {
		t.Fatal(err)
	}
	if self.Name != "m1" || !slices.Equal(self.PeerURLs, []string{"https://192.0.2.1:2380"}) || len(members) != 1 || members[0].ID != self.ID {
		t.Errorf("Local() = %+v, %+v", self, members)
	}
	sctx, scancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer scancel()
	if _, _, err := cli.Local(sctx, etcdtest.Silent(t)); err == nil {
		t.Error("found a member at an endpoint that does not answer")
	}
}

// Self finds the member with the node's name, or a learner at its peer URL that never started. It
// never returns another member.
func TestSelf(t *testing.T) {
	members := []Member{
		{ID: 1, Name: "cp1", PeerURLs: []string{"https://10.0.0.1:2380"}},
		{ID: 2, PeerURLs: []string{"https://10.0.0.2:2380"}},
		{ID: 3, Name: "cp3", PeerURLs: []string{"https://10.0.0.3:2380"}},
	}
	for _, tc := range []struct {
		name, peerURL string
		want          uint64
	}{
		{"cp1", "", 1},
		{"cp1", "https://10.0.0.2:2380", 1},
		{"cp2", "https://10.0.0.2:2380", 2},
		{"cp2", "", 0},
		{"cp4", "https://10.0.0.3:2380", 0},
	} {
		m, ok := Self(members, tc.name, tc.peerURL)
		if ok != (tc.want != 0) || m.ID != tc.want {
			t.Errorf("Self(%s, %q) = %v, %v, want member %d", tc.name, tc.peerURL, m.ID, ok, tc.want)
		}
	}
}

// waitLeader waits until the member with the ID leads etcd, or any member if the ID is 0. It
// returns the last leader it saw.
func waitLeader(t *testing.T, ctx context.Context, cli *Client, id uint64) Member {
	t.Helper()
	var leader Member
	err := poll.UntilDone(ctx, "the leader", 100*time.Millisecond, func(ctx context.Context) (err error) {
		leader, err = cli.Leader(ctx, members(t, cli), nil)
		if err == nil && id != 0 && leader.ID != id {
			return fmt.Errorf("%s leads, not %x", leader, id)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return leader
}

// threeMembers starts the members m1, m2 and m3. The returned client connects to all three, so it
// still works after one of them is removed.
func threeMembers(t *testing.T, ctx context.Context) *Client {
	t.Helper()
	ca := etcdtest.NewCA(t)
	m1 := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m1)
	m2 := join(t, ctx, cli, ca, "m2")
	m3 := join(t, ctx, cli, ca, "m3")
	return dial(t, ca, m1, m2, m3)
}

// The leader hands its leadership to the given member if that is a healthy voter, and otherwise to
// the first healthy voter by name. Nothing is handed off if the member does not lead or there is no
// other healthy voter.
func TestHandOff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cli := threeMembers(t, ctx)
	list := members(t, cli)
	leader := waitLeader(t, ctx, cli, 0)
	others := slices.DeleteFunc(slices.Clone(list), func(m Member) bool { return m.ID == leader.ID })

	if to, err := cli.HandOff(ctx, list, nil, others[0].ID, ""); err != nil || to.ID != 0 {
		t.Errorf("hand off from %s, which does not lead: %v, %v; want nothing", others[0], to, err)
	}
	down := map[uint64]error{}
	for _, m := range others {
		down[m.ID] = errors.New("down")
	}
	if _, err := cli.HandOff(ctx, list, down, leader.ID, ""); err == nil || !strings.Contains(err.Error(), "no other healthy voter") {
		t.Errorf("hand off without another healthy voter: %v", err)
	}
	waitLeader(t, ctx, cli, leader.ID)

	to, err := cli.HandOff(ctx, list, nil, leader.ID, others[1].Name)
	if err != nil {
		t.Fatal(err)
	}
	if to.ID != others[1].ID {
		t.Errorf("handed off to %s, want %s, the member named", to, others[1])
	}
	waitLeader(t, ctx, cli, to.ID)

	// The leader is now others[1]. For a name that is not a member, the first healthy voter takes
	// over.
	list = members(t, cli)
	rest := slices.DeleteFunc(slices.Clone(list), func(m Member) bool { return m.ID == to.ID })
	next, err := cli.HandOff(ctx, list, nil, to.ID, "nope")
	if err != nil {
		t.Fatal(err)
	}
	if next.ID != rest[0].ID {
		t.Errorf("handed off to %s, want %s, the first healthy voter by name", next, rest[0])
	}
	waitLeader(t, ctx, cli, next.ID)
}

// Remove first hands off the leadership of the member it removes. If that fails, it removes the
// member anyway. Logf reports which happened.
func TestRemoveHandsOffTheLeadership(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		timeout time.Duration
		log     string
	}{
		"handed off": {0, "moved etcd's leadership"},
		"failed":     {time.Nanosecond, "could not move"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			cli := threeMembers(t, ctx)
			cli.MoveLeaderTimeout = tc.timeout
			var logged []string
			cli.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			leader := waitLeader(t, ctx, cli, 0)
			// Remove it through the other members, as chalkd's leave does. A removed member stops,
			// and a request that it serves itself fails with "server stopped".
			var others []string
			for _, m := range members(t, cli) {
				if m.ID != leader.ID {
					others = append(others, m.ClientURLs...)
				}
			}
			cli.SetEndpoints(others...)
			if err := cli.Remove(ctx, leader.ID, false, ""); err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(members(t, cli), func(m Member) bool { return m.ID == leader.ID }) {
				t.Errorf("%s is still a member", leader)
			}
			if !slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, tc.log) }) {
				t.Errorf("logged %q, want %q", logged, tc.log)
			}
		})
	}
}

// A reservation belongs to its holder until it expires or is released. Another caller gets the
// holder's name. The holder can renew it, but a shorter renewal does not shorten it. Release and
// Unreserve delete it only for the holder they are given.
func TestReservation(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const key = "/test/reservation"
	if r, err := cli.Reservation(ctx, key); err != nil || r != (Reservation{}) {
		t.Fatalf("Reservation() of none = %+v, %v", r, err)
	}
	if holder, err := cli.Reserve(ctx, key, "a", 30*time.Minute); err != nil || holder != "a" {
		t.Fatalf("Reserve(a) = %q, %v", holder, err)
	}
	if holder, err := cli.Reserve(ctx, key, "b", time.Minute); err != nil || holder != "a" {
		t.Errorf("Reserve(b) = %q, %v; want a's", holder, err)
	}
	if holder, err := cli.Reserve(ctx, key, "a", 5*time.Minute); err != nil || holder != "a" {
		t.Errorf("Reserve(a) for less = %q, %v", holder, err)
	}
	r, err := cli.Reservation(ctx, key)
	if err != nil || r.Holder != "a" || r.Granted != 30*time.Minute || r.TTL <= 5*time.Minute {
		t.Errorf("Reservation() after a shorter one = %+v, %v; want a's of 30m", r, err)
	}
	if released, err := cli.Release(ctx, key, "b", ""); err != nil || released {
		t.Errorf("Release(b) = %v, %v", released, err)
	}
	if released, err := cli.Release(ctx, key, "a", ""); err != nil || !released {
		t.Errorf("Release(a) = %v, %v", released, err)
	}
	if holder, err := cli.Reserved(ctx, key); err != nil || holder != "" {
		t.Errorf("Reserved() after the release = %q, %v", holder, err)
	}
	if holder, err := cli.Reserve(ctx, key, "b", time.Minute); err != nil || holder != "b" {
		t.Errorf("Reserve(b) after the release = %q, %v", holder, err)
	}
	if deleted, holder, err := cli.Unreserve(ctx, key, "a", 0, ""); err != nil || deleted || holder != "b" {
		t.Errorf("Unreserve(a) of b's = %v, %q, %v; want b's kept", deleted, holder, err)
	}
	if deleted, holder, err := cli.Unreserve(ctx, key, "b", 0, ""); err != nil || !deleted || holder != "b" {
		t.Errorf("Unreserve(b) = %v, %q, %v; want b's deleted", deleted, holder, err)
	}
	if deleted, holder, err := cli.Unreserve(ctx, key, "b", 0, ""); err != nil || deleted || holder != "" {
		t.Errorf("Unreserve(b) of none = %v, %q, %v", deleted, holder, err)
	}
}

// Unreserve with a lease deletes the reservation only if it is on that lease and the holder has no
// mark on another one. Without a lease it deletes both.
func TestUnreserveLease(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const key, mark = "/test/reservation", "/test/mark"
	_, first, err := cli.ReserveLease(ctx, key, "a", 5*time.Minute, mark)
	if err != nil || first == 0 {
		t.Fatalf("ReserveLease(a) = %d, %v", first, err)
	}
	_, second, err := cli.ReserveLease(ctx, key, "a", 30*time.Minute, "")
	if err != nil || second == 0 {
		t.Fatalf("ReserveLease(a) for longer = %d, %v", second, err)
	}
	if deleted, holder, err := cli.Unreserve(ctx, key, "a", first, mark); err != nil || deleted || holder != "a" {
		t.Errorf("Unreserve(a) on the lease before = %v, %q, %v; want kept", deleted, holder, err)
	}
	if holder, err := cli.Reserved(ctx, mark); err != nil || holder != "a" {
		t.Errorf("mark after a refused Unreserve = %q, %v", holder, err)
	}
	if deleted, holder, err := cli.Unreserve(ctx, key, "a", second, mark); !errors.Is(err, ErrMarked) || deleted || holder != "a" {
		t.Errorf("Unreserve(a) with a mark on another lease = %v, %q, %v; want ErrMarked", deleted, holder, err)
	}
	if r, err := cli.Reservation(ctx, key); err != nil || r.Holder != "a" || r.Lease != second {
		t.Errorf("Reservation() after a refused Unreserve = %+v, %v", r, err)
	}
	if deleted, _, err := cli.Unreserve(ctx, key, "a", 0, mark); err != nil || !deleted {
		t.Errorf("Unreserve(a) without a lease = %v, %v", deleted, err)
	}
	if holder, err := cli.Reserved(ctx, mark); err != nil || holder != "" {
		t.Errorf("mark after the Unreserve = %q, %v", holder, err)
	}
	_, third, err := cli.ReserveLease(ctx, key, "a", 5*time.Minute, mark)
	if err != nil || third == 0 {
		t.Fatalf("ReserveLease(a) again = %d, %v", third, err)
	}
	if deleted, _, err := cli.Unreserve(ctx, key, "a", third, mark); err != nil || !deleted {
		t.Errorf("Unreserve(a) with the mark on the same lease = %v, %v", deleted, err)
	}
	if holder, err := cli.Reserved(ctx, mark); err != nil || holder != "" {
		t.Errorf("mark after the Unreserve on its lease = %q, %v", holder, err)
	}
}

// racingKV runs a function before the first transaction it passes on. This simulates another client
// that writes between a read and the transaction that depends on it.
type racingKV struct {
	clientv3.KV
	turn func()
}

func (r *racingKV) Txn(ctx context.Context) clientv3.Txn {
	if turn := r.turn; turn != nil {
		r.turn = nil
		turn()
	}
	return r.KV.Txn(ctx)
}

// If the same holder reserves for longer between ReserveLease's read and its write, that lease is
// kept. ReserveLease reads the reservation again and does not shorten it.
func TestReserveLeaseKeepsConcurrentLongerLease(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m)
	other := dial(t, ca, m)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const key, mark = "/test/reservation", "/test/mark"
	cli.KV = &racingKV{KV: cli.KV, turn: func() {
		if holder, err := other.Reserve(ctx, key, "a", 30*time.Minute); err != nil || holder != "a" {
			t.Errorf("concurrent Reserve(a) = %q, %v", holder, err)
		}
	}}
	holder, lease, err := cli.ReserveLease(ctx, key, "a", 5*time.Minute, mark)
	if err != nil || holder != "a" || lease == 0 {
		t.Fatalf("ReserveLease(a) = %q, %d, %v", holder, lease, err)
	}
	r, err := cli.Reservation(ctx, key)
	if err != nil || r.Holder != "a" || r.Granted != 30*time.Minute || r.Lease == lease {
		t.Errorf("Reservation() = %+v, %v; want a's of 30m", r, err)
	}
	// The mark is on the lease that ReserveLease granted.
	resp, err := cli.Get(ctx, mark)
	if err != nil || len(resp.Kvs) != 1 || string(resp.Kvs[0].Value) != "a" || resp.Kvs[0].Lease != lease {
		t.Errorf("mark = %v, %v; want a's on lease %x", resp, err, lease)
	}
}

// Release keeps the reservation while the mark exists. ReleaseLease deletes the mark if it is on
// the given lease, even if the reservation has moved to another one.
func TestReleaseWithMark(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const key, mark = "/test/reservation", "/test/mark"
	if holder, err := cli.Reserve(ctx, key, "a", 30*time.Minute); err != nil || holder != "a" {
		t.Fatalf("Reserve(a) = %q, %v", holder, err)
	}
	// A shorter reservation with a mark keeps the reservation's lease and marks it.
	_, lease, err := cli.ReserveLease(ctx, key, "a", 5*time.Minute, mark)
	if err != nil || lease == 0 {
		t.Fatalf("ReserveLease(a) with a mark = %d, %v", lease, err)
	}
	if r, err := cli.Reservation(ctx, key); err != nil || r.Granted != 30*time.Minute {
		t.Errorf("Reservation() after the mark = %+v, %v; want a's of 30m", r, err)
	}
	if released, err := cli.Release(ctx, key, "a", mark); err != nil || released {
		t.Errorf("Release(a) while marked = %v, %v", released, err)
	}
	if released, err := cli.ReleaseLease(ctx, key, "a", lease, mark); err != nil || released {
		t.Errorf("ReleaseLease of the mark's lease = %v, %v; want the reservation kept", released, err)
	}
	if holder, err := cli.Reserved(ctx, mark); err != nil || holder != "" {
		t.Errorf("mark after ReleaseLease = %q, %v", holder, err)
	}
	if released, err := cli.Release(ctx, key, "a", mark); err != nil || !released {
		t.Errorf("Release(a) once unmarked = %v, %v", released, err)
	}
}

// ReleaseLease deletes a reservation only if it is still on the lease that ReserveLease granted. If
// its holder has moved it to a longer lease, it stays.
func TestReleaseLease(t *testing.T) {
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "m1")
	cli := dial(t, ca, m)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const key = "/test/reservation"
	_, short, err := cli.ReserveLease(ctx, key, "a", 5*time.Minute, "")
	if err != nil || short == 0 {
		t.Fatalf("ReserveLease(a) = %d, %v", short, err)
	}
	if _, kept, err := cli.ReserveLease(ctx, key, "a", time.Minute, ""); err != nil || kept != 0 {
		t.Errorf("ReserveLease(a) for less granted %d, %v", kept, err)
	}
	_, long, err := cli.ReserveLease(ctx, key, "a", 30*time.Minute, "")
	if err != nil || long == 0 || long == short {
		t.Fatalf("ReserveLease(a) for longer = %d, %v", long, err)
	}
	if released, err := cli.ReleaseLease(ctx, key, "a", short, ""); err != nil || released {
		t.Errorf("ReleaseLease of the moved lease = %v, %v", released, err)
	}
	if released, err := cli.ReleaseLease(ctx, key, "a", long, ""); err != nil || !released {
		t.Errorf("ReleaseLease of its lease = %v, %v", released, err)
	}
}
