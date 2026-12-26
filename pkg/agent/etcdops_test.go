package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd/etcdtest"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

func agentOf(s *testNode) *Agent { return &Agent{k: s.k} }

func etcdMembers(t *testing.T, s *testNode) []EtcdMember {
	t.Helper()
	list, err := agentOf(s).EtcdMembers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func removeMember(s *testNode, member string, ignoreQuorum bool) error {
	_, err := agentOf(s).EtcdRemoveMember(context.Background(), member, ignoreQuorum, "")
	return err
}

func leave(s *testNode, throughOthers bool) error {
	return agentOf(s).EtcdLeave(context.Background(), throughOthers, "")
}

// refused reports whether err is a refusal with the reason.
func refused(err error, reason string) bool {
	r, ok := errors.AsType[*Refusal](err)
	return ok && r.Reason == reason
}

// checkLeft checks that the node kept nothing of its membership and stays out of etcd.
func checkLeft(t *testing.T, s *testNode) {
	t.Helper()
	k := s.k
	p := k.state
	if pods, err := os.ReadDir(p.Manifests()); err != nil || len(pods) != 0 {
		t.Errorf("static pods %v, %v after leaving", pods, err)
	}
	for _, f := range []string{p.Pin(), p.BootstrappedMarker(), p.EtcdInitialisedMarker(), p.EtcdInitialCluster(), p.JoiningMarker()} {
		if exists(f) {
			t.Errorf("%s outlived leaving", f)
		}
	}
	if hasData, _ := p.EtcdHasData(); hasData {
		t.Error("etcd's data outlived leaving")
	}
	if m, _, err := p.ReadMembership(); err != nil || m != knode.MembershipLeft {
		t.Errorf("membership = %v, %v after leaving", m, err)
	}
	if got := s.Status(t).State; got != "left etcd; reinstall the node to join the cluster again" {
		t.Errorf("state %q", got)
	}
	// It neither joins nor bootstraps again.
	k.startLoops()
	k.mu.Lock()
	joining := k.joining
	k.mu.Unlock()
	if joining {
		t.Error("a node that left joins again")
	}
	if _, err := s.Bootstrap(context.Background()); err == nil || !strings.Contains(err.Error(), "left etcd") {
		t.Errorf("bootstrap after leaving: %v", err)
	}
	if err := leave(s, false); !refused(err, ReasonLeftEtcd) {
		t.Errorf("leaving again: %v", err)
	}
}

func TestEtcdMembers(t *testing.T) {
	t.Parallel()
	s, _, _ := memberNode(t, "cp2")
	list := etcdMembers(t, s)
	if len(list) != 2 || list[0].Name != "cp2" || list[1].Name != "n1" {
		t.Fatalf("members %v", list)
	}
	for _, m := range list {
		// The ID is hex without leading zeros. A random ID may start with zeros.
		if id, err := strconv.ParseUint(m.ID, 16, 64); m.Learner || m.Unhealthy != "" || len(m.PeerURLs) != 1 || err != nil || m.ID != strconv.FormatUint(id, 16) {
			t.Errorf("member %v, want a healthy voter", m)
		}
	}
}

func TestEtcdRemoveMember(t *testing.T) {
	t.Parallel()
	s, cli, members := memberNode(t, "cp2", "cp3")
	if err := removeMember(s, "n1", false); !refused(err, ReasonOwnMember) || !strings.Contains(err.Error(), "chalkctl k8s etcd-leave --node n1") {
		t.Errorf("removing the node's own member: %v", err)
	}
	if err := removeMember(s, "cp9", false); !refused(err, ReasonUnknownMember) {
		t.Errorf("removing an unknown member: %v", err)
	}
	stoppedMember(s)
	members["cp3"].Stop()
	// Without cp2, only n1 and the stopped cp3 would remain.
	if err := removeMember(s, "cp2", false); !refused(err, ReasonQuorum) || !strings.Contains(err.Error(), "pass --ignore-quorum") {
		t.Errorf("removing cp2 while cp3 is down: %v", err)
	}
	list, err := cli.Members(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cp3, _ := etcd.Find(list, "cp3")
	// Remove it by its ID: a member that never started has no name.
	if err := removeMember(s, fmt.Sprintf("%X", cp3.ID), false); err != nil {
		t.Fatalf("removing the stopped cp3: %v", err)
	}
	if list := etcdMembers(t, s); len(list) != 2 {
		t.Errorf("members %v, want cp2 and n1", list)
	}
}

func TestEtcdLeave(t *testing.T) {
	t.Parallel()
	s, _, members := memberNode(t, "cp2")
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	cp2, err := etcd.Dial([]string{members["cp2"].ClientURL}, etcdtest.ClientTLS(t, *share.EtcdCA))
	if err != nil {
		t.Fatal(err)
	}
	defer cp2.Close()
	if list, err := cp2.Members(context.Background()); err != nil || len(list) != 1 || list[0].Name != "cp2" {
		t.Errorf("members %v, %v after n1 left", list, err)
	}
	checkLeft(t, s)
}

// leavingNode returns a bootstrapped node n1 with the member cp2 beside it. n1's etcd stops once
// its static pod is gone. Once its own member is removed, n1 reaches the cluster through cp2.
func leavingNode(t *testing.T) *testNode {
	t.Helper()
	s, _, members := memberNode(t, "cp2")
	k := s.k
	k.hooks.EtcdStopped = func(context.Context, k8s.Cluster) error { members["n1"].Stop(); return nil }
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		return []string{members["cp2"].ClientURL}, nil
	}
	// Once stopped, the node's own etcd does not answer, and each request to it runs into the
	// timeout.
	k.timing.EtcdTimeout = silentEtcdTimeout
	return s
}

// A leave can be retried when etcd did not stop. The member is gone and the node is marked as left
// by then, and the retry deletes what the first leave kept.
func TestEtcdLeaveRetriedAfterEtcdKeptRunning(t *testing.T) {
	t.Parallel()
	s := leavingNode(t)
	k := s.k
	stopped := k.hooks.EtcdStopped
	k.hooks.EtcdStopped = func(ctx context.Context, c k8s.Cluster) error {
		_ = stopped(ctx, c)
		return errors.New("etcd still listens")
	}
	if err := leave(s, false); err == nil || !strings.Contains(err.Error(), "its etcd did not stop") {
		t.Fatalf("first leave: %v, want its etcd named", err)
	}
	if m, l, err := k.state.ReadMembership(); err != nil || m != knode.MembershipLeft || !l.Pinned || !l.EtcdData {
		t.Fatalf("after the first leave: %v %+v, %v; want left with the pin and etcd's data", m, l, err)
	}
	k.hooks.EtcdStopped = stopped
	if err := leave(s, false); err != nil {
		t.Fatalf("retried leave: %v", err)
	}
	checkLeft(t, s)
}

// A node that is marked as left but still has etcd data finishes the leave locally. No member needs
// to answer.
func TestEtcdLeaveFinishesLocallyOnceLeft(t *testing.T) {
	t.Parallel()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	p := k.state
	k.o.LocalEtcd = "https://127.0.0.1:1"
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		return nil, errors.New("no control plane answers")
	}
	k.hooks.EtcdStopped = func(context.Context, k8s.Cluster) error { return nil }
	write(t, p.BootstrappedMarker(), "")
	write(t, p.EtcdInitialisedMarker(), "")
	write(t, filepath.Join(p.EtcdData, "member", "snap", "db"), "")
	if err := p.RenderStaticPods(); err != nil {
		t.Fatal(err)
	}
	if err := p.MarkLeft(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := leave(s, false); err != nil {
		t.Fatalf("leave of a node marked left: %v", err)
	}
	checkLeft(t, s)
}

// A leave that was interrupted while it cleared the membership can be retried. The retry also
// removes the bootstrapped marker and the pin.
func TestEtcdLeaveRetriedAfterPartialClear(t *testing.T) {
	t.Parallel()
	s := leavingNode(t)
	p := s.k.state
	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	write(t, p.BootstrappedMarker(), "")
	write(t, p.Pin(), "192.168.100.11\n")
	if err := leave(s, false); err != nil {
		t.Fatalf("retried leave: %v", err)
	}
	checkLeft(t, s)
}

// A node that left and still has only the joining marker counts as left. Another leave is refused
// with that reason.
func TestEtcdLeaveAfterLeftWithJoiningMarker(t *testing.T) {
	t.Parallel()
	s := leavingNode(t)
	p := s.k.state
	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	write(t, p.JoiningMarker(), "https://192.168.100.11:6443\n")
	if err := leave(s, false); !refused(err, ReasonLeftEtcd) || !strings.Contains(err.Error(), "the node left etcd already") {
		t.Fatalf("leave again: %v, want a refusal saying it left already", err)
	}
}

// A node can leave even when an operator removed its member while it was joining. Nothing is left
// to remove in etcd, and the node deletes what the join left behind.
func TestEtcdLeaveAfterMemberRemoved(t *testing.T) {
	t.Parallel()
	s, _, cli := joiningNode(t)
	k := s.k
	k.hooks.EtcdStopped = func(context.Context, k8s.Cluster) error { return nil }
	// The node's own etcd does not answer, so each request to it runs into the timeout.
	k.timing.EtcdTimeout = silentEtcdTimeout
	k.startLoops()
	testwait.Eventually(t, "the learner's state", func() bool { return strings.Contains(s.Status(t).State, "catches up") })
	learner := slices.IndexFunc(members(t, cli), func(m etcd.Member) bool { return m.Learner })
	if learner < 0 {
		t.Fatal("no learner")
	}
	if err := cli.Remove(context.Background(), members(t, cli)[learner].ID, false, ""); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the join to stop", func() bool {
		return strings.Contains(s.Status(t).State, "run chalkctl k8s etcd-leave --node n1 and reinstall the node")
	})
	// Stands for the data the learner's etcd wrote.
	write(t, filepath.Join(k.state.EtcdData, "member", "snap", "db"), "")

	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	if list := members(t, cli); len(list) != 1 || list[0].Name != "cp0" {
		t.Errorf("members %+v, want cp0 alone", list)
	}
	checkLeft(t, s)
}

// stoppedMember shortens the health checks of a test that stops a member, because each check waits
// the full timeout for it. Five seconds are still enough for the running members on a busy machine.
func stoppedMember(s *testNode) {
	s.k.timing.EtcdStatusTimeout = 5 * time.Second
}

// otherMembersOnly makes the node's own etcd member stop answering, while the API server lists
// the other members.
func otherMembersOnly(t *testing.T, s *testNode, others ...*etcdtest.Member) {
	t.Helper()
	k := s.k
	k.o.LocalEtcd = etcdtest.Silent(t)
	k.timing.EtcdTimeout = silentEtcdTimeout
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		var urls []string
		for _, m := range others {
			urls = append(urls, m.ClientURL)
		}
		return urls, nil
	}
}

// A bootstrapped node whose own etcd member does not answer leaves through the other members only
// when forced. This happens when the node lost its pinned address and its etcd cannot run.
func TestEtcdLeaveNeedsLocalMemberOrForce(t *testing.T) {
	t.Parallel()
	s, cli, others := memberNode(t, "cp2", "cp3")
	otherMembersOnly(t, s, others["cp2"], others["cp3"])
	err := leave(s, false)
	if !refused(err, ReasonMemberSilent) || !strings.Contains(err.Error(), "does not answer") || !strings.Contains(err.Error(), "--through-others") {
		t.Errorf("leaving while the node's member does not answer: %v", err)
	}
	p := s.k.state
	if !exists(p.Pin()) || !exists(p.BootstrappedMarker()) || exists(p.LeftMarker()) || len(members(t, cli)) != 3 {
		t.Error("a refused leave changed the node")
	}
	if pods, _ := os.ReadDir(p.Manifests()); len(pods) != 4 {
		t.Errorf("static pods %v after a refused leave", pods)
	}
	if err := leave(s, true); err != nil {
		t.Fatalf("forced leave: %v", err)
	}
	// n1's member stopped when it was removed.
	cli.SetEndpoints(others["cp2"].ClientURL)
	if list := members(t, cli); len(list) != 2 || slices.ContainsFunc(list, func(m etcd.Member) bool { return m.Name == "n1" }) {
		t.Errorf("members %+v after n1 left", list)
	}
	checkLeft(t, s)
}

// A bootstrapped node whose member an operator removed can leave without --through-others, even
// though its etcd no longer answers.
func TestEtcdLeaveAfterOwnMemberRemoved(t *testing.T) {
	t.Parallel()
	s, _, members := memberNode(t, "cp2", "cp3")
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	cp2, err := etcd.Dial([]string{members["cp2"].ClientURL}, etcdtest.ClientTLS(t, *share.EtcdCA))
	if err != nil {
		t.Fatal(err)
	}
	cp2.RetryInterval = etcdRetry
	defer cp2.Close()
	list, err := cp2.Members(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n1, err := etcd.Find(list, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp2.Remove(context.Background(), n1.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	otherMembersOnly(t, s, members["cp2"], members["cp3"])
	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	checkLeft(t, s)
}

// A node leaves only if the remaining voters keep a healthy quorum. Otherwise nothing changes.
func TestEtcdLeaveRefusedWithoutQuorum(t *testing.T) {
	t.Parallel()
	s, _, members := memberNode(t, "cp2", "cp3")
	stoppedMember(s)
	members["cp3"].Stop()
	err := leave(s, false)
	if !refused(err, ReasonQuorum) {
		t.Errorf("leaving while cp3 is down: %v", err)
	}
	p := s.k.state
	if !exists(p.Pin()) || !exists(p.BootstrappedMarker()) || exists(p.LeftMarker()) || len(etcdMembers(t, s)) != 3 {
		t.Error("a refused leave changed the node")
	}
	if pods, _ := os.ReadDir(p.Manifests()); len(pods) != 4 {
		t.Errorf("static pods %v after a refused leave", pods)
	}
}

// vipProcess records what the agent asks chalkos-k8s vip.
type vipProcess struct {
	mu       sync.Mutex
	requests []string
}

func (v *vipProcess) add(request string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.requests = append(v.requests, request)
}

func (v *vipProcess) asked() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.requests)
}

// serveVIPProcess gives the cluster of the node s a VIP and serves the socket of a chalkos-k8s vip
// that s then asks. onRelease runs while the process releases the VIPs.
func serveVIPProcess(t *testing.T, s *testNode, onRelease func()) *vipProcess {
	t.Helper()
	withVIP(t, s.k.state.Cluster)
	s.k.o.NoVIP, s.k.o.VIPSocket = true, filepath.Join(t.TempDir(), "vip.sock")
	v := &vipProcess{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /vip/release", func(w http.ResponseWriter, _ *http.Request) {
		v.add("release")
		onRelease()
		answer(w, rollout.VIPReleased{Released: true}, nil)
	})
	mux.HandleFunc("POST /vip/resume", func(w http.ResponseWriter, _ *http.Request) {
		v.add("resume")
		// Another leave must not release the VIPs before this resume.
		if s.k.membership.TryLock() {
			s.k.membership.Unlock()
			t.Error("the membership lock is free during the resume")
		}
		answer(w, rollout.VIPResumed{Resumed: true}, nil)
	})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- serve(ctx, s.k.o.VIPSocket, mux) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	testwait.Eventually(t, "the socket of chalkos-k8s vip", func() bool { return exists(s.k.o.VIPSocket) })
	return v
}

// On a node, chalkos-k8s vip runs the VIP election. A node that leaves etcd asks it to release the
// VIPs while the node is still a member, so that another control plane takes them over at once.
func TestEtcdLeaveReleasesTheVIPs(t *testing.T) {
	t.Parallel()
	s, _, _ := memberNode(t, "cp2")
	v := serveVIPProcess(t, s, func() {
		if members, err := agentOf(s).EtcdMembers(context.Background()); err != nil || len(members) != 2 {
			t.Errorf("members %v, %v while the VIPs are released, want cp2 and n1", members, err)
		}
		if m, _, err := s.k.state.ReadMembership(); err != nil || m != knode.MembershipBootstrapped {
			t.Errorf("membership %v, %v while the VIPs are released, want a bootstrapped node", m, err)
		}
	})
	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	if asked := v.asked(); !slices.Equal(asked, []string{"release"}) {
		t.Errorf("chalkos-k8s vip was asked for %v, want one release", asked)
	}
	checkLeft(t, s)
}

// A node whose leave fails after it released the VIPs stays a member and takes part in the VIP
// election again.
func TestEtcdLeaveThatFailsResumesTheVIPs(t *testing.T) {
	t.Parallel()
	s, _, _ := memberNode(t, "cp2")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v := serveVIPProcess(t, s, cancel)
	if err := agentOf(s).EtcdLeave(ctx, false, ""); err == nil {
		t.Fatal("the node left although its request was cancelled")
	}
	if asked := v.asked(); !slices.Equal(asked, []string{"release", "resume"}) {
		t.Errorf("chalkos-k8s vip was asked for %v, want a release and then a resume", asked)
	}
}

// A node whose leave is refused keeps the VIPs.
func TestEtcdLeaveRefusedKeepsTheVIPs(t *testing.T) {
	t.Parallel()
	s, _, members := memberNode(t, "cp2", "cp3")
	stoppedMember(s)
	members["cp3"].Stop()
	v := serveVIPProcess(t, s, func() {})
	if err := leave(s, false); !refused(err, ReasonQuorum) {
		t.Errorf("leaving while cp3 is down: %v", err)
	}
	if asked := v.asked(); len(asked) != 0 {
		t.Errorf("chalkos-k8s vip was asked for %v by a refused leave", asked)
	}
}

// A node leaves although its chalkos-k8s vip does not run. The VIPs' lease then expires.
func TestEtcdLeaveWithoutTheVIPProcess(t *testing.T) {
	t.Parallel()
	s, _, _ := memberNode(t, "cp2")
	withVIP(t, s.k.state.Cluster)
	s.k.o.NoVIP, s.k.o.VIPSocket = true, filepath.Join(t.TempDir(), "vip.sock")
	if err := leave(s, false); err != nil {
		t.Fatal(err)
	}
	checkLeft(t, s)
}

// Listing and leaving etcd are refused on a node that is no etcd member. A worker is refused as a
// worker, and a control plane that is not bootstrapped as a non-member. A control plane without
// materials cannot leave either, but its error is no refusal, so the hook etcd-leave answers RETRY.
func TestEtcdNeedsMember(t *testing.T) {
	worker := kubernetesNode(t, k8s.KindWorker, true)
	waiting := kubernetesNode(t, k8s.KindControlPlane, true)
	for name, tc := range map[string]struct {
		s      *testNode
		reason string
	}{"worker": {worker, ReasonNotControlPlane}, "not bootstrapped": {waiting, ReasonNotEtcdMember}} {
		if _, err := agentOf(tc.s).EtcdMembers(context.Background()); !refused(err, tc.reason) {
			t.Errorf("members on %s: %v, want %s", name, err, tc.reason)
		}
		if err := leave(tc.s, false); !refused(err, tc.reason) {
			t.Errorf("leaving on %s: %v, want %s", name, err, tc.reason)
		}
	}
	if err := leave(waiting, false); err == nil || err.Error() != "the node is not an etcd member" {
		t.Errorf("leaving on a node that is not bootstrapped: %v, want %q", err, "the node is not an etcd member")
	}
	err := leave(kubernetesNode(t, k8s.KindControlPlane, false), false)
	if _, isRefusal := errors.AsType[*Refusal](err); isRefusal || !errors.Is(err, knode.ErrNoMaterials) {
		t.Errorf("leaving without materials: %v, want %v and no refusal", err, knode.ErrNoMaterials)
	}
}

// Leaving waits for the lock on the control plane's certificates. A renewal holds it while it
// renders the static pods, so no renewal can render them again after the node removed them.
func TestEtcdLeaveWaitsForTheCertificateLock(t *testing.T) {
	t.Parallel()
	s, _, _ := memberNode(t, "cp2")
	p := s.k.state
	unlock, err := p.LockPKI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The leave tries to take the lock after etcd removed the member.
	tried := closedAfterWriting(t, filepath.Join(p.RunDir, ".pki.lock"))
	left := make(chan error, 1)
	go func() { left <- leave(s, false) }()
	select {
	case err := <-tried:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-left:
		t.Fatalf("the leave ended (%v) before it tried the certificates' lock", err)
	case <-time.After(time.Minute):
		t.Fatal("the leave did not try the certificates' lock")
	}
	if exists(p.LeftMarker()) {
		t.Error("the node left while a renewal held the certificates' lock")
	}
	if pods, _ := os.ReadDir(p.Manifests()); len(pods) != 4 {
		t.Errorf("static pods %v while a renewal held the certificates' lock", pods)
	}
	unlock()
	select {
	case err := <-left:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the leave did not end once the lock was released")
	}
	checkLeft(t, s)
}

// A leader that leaves hands etcd's leadership to the member given in the request.
func TestEtcdLeaveHandsOffToTheNamedMember(t *testing.T) {
	t.Parallel()
	s, cli, members := memberNode(t, "cp2", "cp3")
	k := s.k
	k.hooks.EtcdStopped = func(context.Context, k8s.Cluster) error { members["n1"].Stop(); return nil }
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		return []string{members["cp2"].ClientURL, members["cp3"].ClientURL}, nil
	}
	k.timing.EtcdTimeout = silentEtcdTimeout
	var mu sync.Mutex
	var logged []string
	k.hooks.EtcdLogf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Make n1 the leader first, so that its leave has to hand the leadership off.
	err := poll.UntilDone(ctx, "n1 to lead", 100*time.Millisecond, func(ctx context.Context) error {
		list, err := cli.Members(ctx)
		if err != nil {
			return err
		}
		leader, err := cli.Leader(ctx, list, nil)
		if err != nil || leader.Name == "n1" {
			return err
		}
		_, err = cli.HandOff(ctx, list, nil, leader.ID, "n1")
		return cmp.Or(err, errors.New("n1 does not lead yet"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agentOf(s).EtcdLeave(context.Background(), false, "cp3"); err != nil {
		t.Fatal(err)
	}
	// The log proves that the hand-off moved the leadership. Otherwise cp3 could have won an
	// election by chance.
	mu.Lock()
	want := "moved etcd's leadership from the member n1 to cp3 before its removal"
	if !slices.Contains(logged, want) {
		t.Errorf("logged %q, want %q", logged, want)
	}
	mu.Unlock()
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	cp3, err := etcd.Dial([]string{members["cp3"].ClientURL}, etcdtest.ClientTLS(t, *share.EtcdCA))
	if err != nil {
		t.Fatal(err)
	}
	defer cp3.Close()
	list, err := cp3.Members(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if leader, err := cp3.Leader(ctx, list, nil); err != nil || leader.Name != "cp3" {
		t.Errorf("the leader after n1 left is %v, %v; want cp3", leader, err)
	}
}

// TestRemoveError checks that a removal can be retried when etcd did not answer in time, but not
// when etcd refused it.
func TestRemoveError(t *testing.T) {
	for _, c := range []struct {
		err     error
		refused bool
	}{
		{fmt.Errorf("remove the member 1: %w", context.DeadlineExceeded), false},
		{context.Canceled, false},
		{status.Error(codes.Unavailable, "no connection"), false},
		{fmt.Errorf("remove the member 1: %w", status.Error(codes.DeadlineExceeded, "too slow")), false},
		{rpctypes.ErrUnhealthy, false},
		{rpctypes.ErrMemberNotFound, true},
	} {
		if got := refused(removeError(c.err), ReasonRefused); got != c.refused {
			t.Errorf("removeError(%v) refused %v, want %v", c.err, got, c.refused)
		}
	}
}

// A member's ID is listed in hex without leading zeros, the format the agent's other messages print
// and etcd.Find accepts.
func TestMemberIDHex(t *testing.T) {
	m := memberOf(etcd.Member{ID: 0x0bcdef0123456789, Name: "cp2"}, nil, 0)
	if m.ID != "bcdef0123456789" {
		t.Errorf("ID = %q", m.ID)
	}
	if found, err := etcd.Find([]etcd.Member{{ID: 0x0bcdef0123456789, Name: "cp2"}}, m.ID); err != nil || found.Name != "cp2" {
		t.Errorf("Find(%q) = %+v, %v", m.ID, found, err)
	}
}
