package agent

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd/etcdtest"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// joinPeerURL is the peer URL of the joining node's etcd: the node's address in joiningNode and
// etcd's peer port.
const joinPeerURL = "https://127.0.0.2:2380"

// joiningNode returns a control-plane node at 127.0.0.2 that is not bootstrapped, and the running
// member cp0 of the cluster at its endpoint.
func joiningNode(t *testing.T) (*testNode, *etcdtest.Member, *etcd.Client) {
	t.Helper()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	if err := k.state.Prepare(time.Now(), kubernetestest.NodeIP("127.0.0.2"), nil); err != nil {
		t.Fatal(err)
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	cp0 := etcdtest.StartNew(t, *share.EtcdCA, "cp0")
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		return []string{cp0.ClientURL}, nil
	}
	k.hooks.ClusterAnswers = func(context.Context, k8s.Cluster, kpki.Secrets) (bool, error) { return true, nil }
	k.timing.JoinRetry = 50 * time.Millisecond
	k.timing.Poll, k.timing.EtcdRetry = 50*time.Millisecond, etcdRetry
	cli, err := etcd.Dial([]string{cp0.ClientURL}, etcdtest.ClientTLS(t, *share.EtcdCA))
	if err != nil {
		t.Fatal(err)
	}
	cli.RetryInterval = etcdRetry
	t.Cleanup(func() { cli.Close() })
	return s, cp0, cli
}

func members(t *testing.T, cli *etcd.Client) []etcd.Member {
	t.Helper()
	list, err := cli.Members(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A control plane that is not bootstrapped joins the cluster at its endpoint as a learner. At first
// it starts only etcd. Once promoted, it starts the rest of its control plane and the control
// plane's loop.
func TestJoin(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	p := k.state
	share, _ := p.ReadSecrets()
	applied := make(chan struct{})
	k.hooks.ControlPlane = func(ctx context.Context, _ kpki.Secrets, done func(int)) error {
		done(19)
		close(applied)
		<-ctx.Done()
		return ctx.Err()
	}
	k.startLoops()
	testwait.Eventually(t, "etcd's static pod", func() bool { return exists(filepath.Join(p.Manifests(), "etcd.json")) })
	testwait.Eventually(t, "the learner's state", func() bool { return strings.Contains(s.Status(t).State, "catches up") })
	if pods, _ := os.ReadDir(p.Manifests()); len(pods) != 1 {
		t.Errorf("static pods %v, want etcd alone while it is a learner", pods)
	}
	pin, err := p.ReadPin()
	if err != nil || len(pin) != 1 || pin[0].String() != "127.0.0.2" {
		t.Fatalf("pin = %v, %v", pin, err)
	}
	// The peers know the learner by the pinned address. It has not started, so it has no name and
	// sorts first.
	if list := members(t, cli); len(list) != 2 || !slices.Equal(list[0].PeerURLs, []string{k8s.EtcdPeerURL(pin[0])}) {
		t.Errorf("members %+v, want the learner at the pinned address %s", list, pin[0])
	}
	initial, err := os.ReadFile(p.EtcdInitialCluster())
	if err != nil {
		t.Fatal(err)
	}
	// Do what the kubelet does with etcd's static pod: run etcd, which writes its data.
	etcdtest.StartExisting(t, *share.EtcdCA, "n1", joinPeerURL, strings.TrimSpace(string(initial)))
	write(t, filepath.Join(p.EtcdData, "member", "snap", "db"), "")

	select {
	case <-applied:
	case <-time.After(time.Minute):
		t.Fatal("the control plane's loop did not start after the join")
	}
	if m, _, _ := p.ReadMembership(); m != knode.MembershipBootstrapped {
		t.Error("the joined node is not marked bootstrapped")
	}
	if initialised, _ := p.EtcdInitialised(); !initialised {
		t.Error("the joined node's etcd is not marked initialised")
	}
	if pods, _ := os.ReadDir(p.Manifests()); len(pods) != 4 {
		t.Errorf("static pods %v after the join", pods)
	}
	list := members(t, cli)
	if len(list) != 2 || list[1].Name != "n1" || list[1].Learner {
		t.Errorf("members %+v, want the voter n1", list)
	}
	if got := s.Status(t).State; got != "bootstrapped" {
		t.Errorf("state %q after the join", got)
	}
	// The node is a member now, so a bootstrap must be refused.
	_, err = s.Bootstrap(context.Background())
	if !errors.Is(err, ErrBootstrappedAlready) {
		t.Errorf("bootstrap after the join: %v, want ErrBootstrappedAlready", err)
	}
}

// A member at the node's address that the node does not remember adding is stale. The join stops
// and reports it until an operator removes it.
func TestJoinStopsAtStaleMember(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	stale, _, err := cli.AddLearner(context.Background(), "n1", joinPeerURL)
	if err != nil {
		t.Fatal(err)
	}
	k.startLoops()
	want := "joining the cluster at https://192.168.100.11:6443: etcd has a member " + fmt.Sprintf("%x", stale.ID) + " (not started, " + joinPeerURL + ") already; remove it with chalkctl k8s etcd-remove-member --member " + fmt.Sprintf("%x", stale.ID)
	testwait.Eventually(t, "the stale member's state", func() bool { return s.Status(t).State == want })
	if exists(k.state.Pin()) || exists(k.state.EtcdInitialCluster()) {
		t.Error("a node that found a stale member pinned itself or prepared etcd")
	}
	if err := cli.Remove(context.Background(), stale.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the join to go on", func() bool { return strings.Contains(s.Status(t).State, "catches up") })
	list := members(t, cli)
	if len(list) != 2 || list[1].ID == stale.ID {
		t.Errorf("members %+v, want cp0 and a new learner", list)
	}
}

// A node that already pinned itself and added its learner continues with that learner.
func TestJoinResumes(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	ips, err := k.state.ReadNodeIPs()
	if err != nil {
		t.Fatal(err)
	}
	if err := k.state.MarkJoining("https://192.168.100.11:6443"); err != nil {
		t.Fatal(err)
	}
	if err := k.state.WritePin(ips); err != nil {
		t.Fatal(err)
	}
	added, _, err := cli.AddLearner(context.Background(), "n1", joinPeerURL)
	if err != nil {
		t.Fatal(err)
	}
	k.startLoops()
	testwait.Eventually(t, "the learner's state", func() bool { return strings.Contains(s.Status(t).State, "catches up") })
	if list := members(t, cli); len(list) != 2 || !slices.ContainsFunc(list, func(m etcd.Member) bool { return m.ID == added.ID }) {
		t.Errorf("members %+v, want cp0 and the learner added before", list)
	}
	if !exists(k.state.EtcdInitialCluster()) {
		t.Error("the resumed join did not record its initial cluster")
	}
}

// Without a cluster at the endpoint, the node waits for a bootstrap or for the cluster to appear.
func TestJoinWaitsForCluster(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	k.timing.JoinRetry = 10 * time.Millisecond
	var asked atomic.Int32
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		asked.Add(1)
		return nil, errors.New("connection refused")
	}
	k.startLoops()
	testwait.Eventually(t, "the join to ask for the cluster", func() bool { return asked.Load() > 1 })
	if got := s.Status(t).State; got != "waiting for the cluster at https://192.168.100.11:6443; bootstrap only the first control plane of a new cluster" {
		t.Errorf("state %q", got)
	}
	if exists(k.state.Pin()) {
		t.Error("a node waiting for the cluster pinned itself")
	}
	// A bootstrap ends the join.
	if _, err := s.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the join to stop", func() bool {
		k.mu.Lock()
		defer k.mu.Unlock()
		return !k.joining
	})
}

func TestBootstrapRefusedWhileClusterAnswers(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	k.hooks.ClusterAnswers = func(context.Context, k8s.Cluster, kpki.Secrets) (bool, error) { return true, nil }
	_, err := s.Bootstrap(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the cluster's API server answers at https://192.168.100.11:6443") {
		t.Errorf("bootstrap: %v", err)
	}
	if exists(k.state.Pin()) || exists(k.state.BootstrappedMarker()) {
		t.Error("a refused bootstrap pinned or marked the node")
	}
}

// TestBootstrapFailsWhenClusterUnknown checks that a bootstrap stops when it cannot tell whether
// the cluster's API server answers.
func TestBootstrapFailsWhenClusterUnknown(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	k.hooks.ClusterAnswers = func(context.Context, k8s.Cluster, kpki.Secrets) (bool, error) {
		return false, errors.New("the share's CA: no PEM certificate")
	}
	_, err := s.Bootstrap(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("bootstrap: %v", err)
	}
	if exists(k.state.Pin()) || exists(k.state.BootstrappedMarker()) {
		t.Error("a failed bootstrap pinned or marked the node")
	}
}

func TestBootstrapRefusedWhileJoining(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.EtcdInitialCluster(), "cp0=https://192.168.100.10:2380,n1=https://192.168.100.11:2380\n")
	_, err := s.Bootstrap(context.Background())
	if err == nil || !strings.Contains(err.Error(), "joining the cluster") {
		t.Errorf("bootstrap of a joining node: %v", err)
	}
	if err := os.Remove(k.state.EtcdInitialCluster()); err != nil {
		t.Fatal(err)
	}
	k.membership.Lock()
	_, err = s.Bootstrap(context.Background())
	k.membership.Unlock()
	if err == nil || !strings.Contains(err.Error(), "joining the cluster") {
		t.Errorf("bootstrap during a join: %v", err)
	}
}

// stallJoin starts a join that cannot add its learner and waits until it tried. etcd takes one
// learner at a time, and the cluster already has another.
func stallJoin(t *testing.T, s *testNode, cli *etcd.Client) etcd.Member {
	t.Helper()
	k := s.k
	other, _, err := cli.AddLearner(context.Background(), "other", etcdtest.PeerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	k.startLoops()
	testwait.Eventually(t, "the join to fail adding its learner", func() bool {
		return strings.Contains(s.Status(t).State, "add this node to etcd as a learner")
	})
	return other
}

func stopJoin(t *testing.T, k *side) {
	t.Helper()
	k.stop()
	testwait.Eventually(t, "the join to stop", func() bool {
		k.mu.Lock()
		defer k.mu.Unlock()
		return !k.joining
	})
}

// A node whose learner may have been added, even though the reply was lost, never bootstraps its
// own cluster.
func TestBootstrapRefusedAfterJoinStarted(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	p := k.state
	other := stallJoin(t, s, cli)
	stopJoin(t, k)
	// The member was added, but the node never learned of it.
	if err := cli.Remove(context.Background(), other.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cli.AddLearner(context.Background(), "", joinPeerURL); err != nil {
		t.Fatal(err)
	}
	k.hooks.ClusterAnswers = func(context.Context, k8s.Cluster, kpki.Secrets) (bool, error) { return false, nil }
	_, err := s.Bootstrap(context.Background())
	want := "the node started joining the cluster at https://192.168.100.11:6443; finish the join or remove its member and reinstall"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("bootstrap: %v, want %q", err, want)
	}
	if exists(p.BootstrappedMarker()) || exists(p.EtcdInitialCluster()) || exists(p.EtcdInitialisedMarker()) {
		t.Error("a refused bootstrap marked the node")
	}
	if pods, _ := os.ReadDir(p.Manifests()); len(pods) != 0 {
		t.Errorf("static pods %v after a refused bootstrap", pods)
	}
}

// Once the join has started, the status shows the join and why it stalls, and never that it waits
// for the cluster.
func TestJoinStatusAfterStall(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	var unreachable atomic.Bool
	endpoints := k.hooks.EtcdEndpoints
	k.hooks.EtcdEndpoints = func(ctx context.Context, c k8s.Cluster, share kpki.Secrets, self []netip.Addr) ([]string, error) {
		if unreachable.Load() {
			return nil, errors.New("connection refused")
		}
		return endpoints(ctx, c, share, self)
	}
	stallJoin(t, s, cli)
	const prefix = "joining the cluster at https://192.168.100.11:6443: "
	// Each attempt starts by checking etcd's members, so the state shows the failure only
	// between attempts.
	testwait.Eventually(t, "the stall's state", func() bool {
		got := s.Status(t).State
		return strings.HasPrefix(got, prefix+"add this node to etcd as a learner") && strings.HasSuffix(got, "; trying again")
	})
	unreachable.Store(true)
	testwait.Eventually(t, "the unreachable cluster's state", func() bool { return s.Status(t).State == prefix+"connection refused" })
	// A restarted chalkd remembers the join.
	fresh := newSide(Options{Paths: k.state.Paths})
	st, err := fresh.status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(st.State, prefix) {
		t.Errorf("state %q after a restart", st.State)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Requests to etcd end after the timeout, so a cluster that does not answer cannot block the join,
// which tries again.
func TestJoinBoundsEtcdRequests(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	k.timing.JoinRetry = 10 * time.Millisecond
	k.timing.EtcdTimeout = 100 * time.Millisecond
	silent := etcdtest.Silent(t)
	var asked atomic.Int32
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		asked.Add(1)
		return []string{silent}, nil
	}
	k.startLoops()
	testwait.Eventually(t, "the join to try again", func() bool { return asked.Load() > 2 })
	testwait.Eventually(t, "the unanswered request's state", func() bool {
		return strings.Contains(s.Status(t).State, "no etcd endpoint answered")
	})
	if exists(k.state.JoiningMarker()) || exists(k.state.Pin()) {
		t.Error("a join that reached no etcd member marked or pinned the node")
	}
	if !k.membership.TryLock() {
		t.Fatal("the join holds the membership lock")
	}
	k.membership.Unlock()
}

// Endpoints that belong to two etcd clusters, as after two separate bootstraps, are refused before
// the node adds itself.
func TestJoinRefusesSplitClusters(t *testing.T) {
	s, cp0, cli := joiningNode(t)
	k := s.k
	share, _ := k.state.ReadSecrets()
	other := etcdtest.StartNew(t, *share.EtcdCA, "other")
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		return []string{cp0.ClientURL, other.ClientURL}, nil
	}
	k.startLoops()
	// Each attempt starts by checking etcd's members, so the state shows the split only between
	// attempts.
	testwait.Eventually(t, "the split's state", func() bool {
		got := s.Status(t).State
		return strings.Contains(got, "the endpoints belong to different etcd clusters (") && strings.Contains(got, "two nodes were bootstrapped separately")
	})
	stopJoin(t, k)
	if list := members(t, cli); len(list) != 1 {
		t.Errorf("members %+v, want cp0 alone", list)
	}
	otherCli, err := etcd.Dial([]string{other.ClientURL}, etcdtest.ClientTLS(t, *share.EtcdCA))
	if err != nil {
		t.Fatal(err)
	}
	defer otherCli.Close()
	if list := members(t, otherCli); len(list) != 1 {
		t.Errorf("members %+v of the other cluster, want it alone", list)
	}
	if exists(k.state.JoiningMarker()) || exists(k.state.Pin()) {
		t.Error("a refused join marked or pinned the node")
	}
}

// A bootstrapped control plane reports a split when its etcd belongs to a different cluster than
// the other control planes'. It changes nothing.
func TestControlPlaneReportsSplit(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.BootstrappedMarker(), "")
	write(t, k.state.Pin(), "192.168.100.11\n")
	share, _ := k.state.ReadSecrets()
	local := etcdtest.StartNew(t, *share.EtcdCA, "n1")
	other := etcdtest.StartNew(t, *share.EtcdCA, "cp0")
	k.o.LocalEtcd = local.ClientURL
	k.hooks.EtcdEndpoints = func(context.Context, k8s.Cluster, kpki.Secrets, []netip.Addr) ([]string, error) {
		return []string{other.ClientURL}, nil
	}
	k.hooks.ControlPlane = func(ctx context.Context, _ kpki.Secrets, _ func(int)) error {
		<-ctx.Done()
		return ctx.Err()
	}
	k.startLoops()
	testwait.Eventually(t, "the split's state", func() bool {
		return strings.HasPrefix(s.Status(t).State, "bootstrapped: the endpoints belong to different etcd clusters (")
	})
	for _, m := range []*etcdtest.Member{local, other} {
		cli, err := etcd.Dial([]string{m.ClientURL}, etcdtest.ClientTLS(t, *share.EtcdCA))
		if err != nil {
			t.Fatal(err)
		}
		if list := members(t, cli); len(list) != 1 {
			t.Errorf("members %+v, want %s alone", list, m.Name)
		}
		cli.Close()
	}
}

// A node without a member of its own that has etcd data from an earlier membership refuses to join
// and deletes nothing.
func TestJoinRefusesEarlierEtcdData(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	db := filepath.Join(k.state.EtcdData, "member", "snap", "db")
	write(t, db, "")
	k.startLoops()
	want := "joining the cluster at https://192.168.100.11:6443: etcd data from an earlier membership is present on VAR; run chalkctl k8s etcd-leave --node n1 and reinstall the node"
	testwait.Eventually(t, "the refusal's state", func() bool { return s.Status(t).State == want })
	stopJoin(t, k)
	if list := members(t, cli); len(list) != 1 {
		t.Errorf("members %+v, want cp0 alone", list)
	}
	if exists(k.state.JoiningMarker()) || exists(k.state.Pin()) {
		t.Error("a refused join marked or pinned the node")
	}
	if !exists(db) {
		t.Error("the join deleted etcd's data")
	}
}

// The join stops when its learner is removed, and keeps the files it wrote.
func TestJoinStopsWhenLearnerRemoved(t *testing.T) {
	s, _, cli := joiningNode(t)
	k := s.k
	k.startLoops()
	testwait.Eventually(t, "the learner's state", func() bool { return strings.Contains(s.Status(t).State, "catches up") })
	learner := slices.IndexFunc(members(t, cli), func(m etcd.Member) bool { return m.Learner })
	if learner < 0 {
		t.Fatal("no learner")
	}
	if err := cli.Remove(context.Background(), members(t, cli)[learner].ID, false, ""); err != nil {
		t.Fatal(err)
	}
	want := "joining the cluster at https://192.168.100.11:6443: the node's etcd member was removed while joining; run chalkctl k8s etcd-leave --node n1 and reinstall the node"
	testwait.Eventually(t, "the join to stop", func() bool {
		k.mu.Lock()
		defer k.mu.Unlock()
		return !k.joining
	})
	if got := s.Status(t).State; got != want {
		t.Errorf("state %q, want %q", got, want)
	}
	if list := members(t, cli); len(list) != 1 {
		t.Errorf("members %+v, want cp0 alone", list)
	}
	for _, f := range []string{k.state.JoiningMarker(), k.state.Pin(), k.state.EtcdInitialCluster()} {
		if !exists(f) {
			t.Errorf("the stopped join removed %s", f)
		}
	}

	// A join resumed later stops again and does not add another learner.
	k.setJoinStep("")
	k.startLoops()
	testwait.Eventually(t, "the resumed join to stop", func() bool {
		k.mu.Lock()
		joining := k.joining
		k.mu.Unlock()
		return !joining && s.Status(t).State == want
	})
	if list := members(t, cli); len(list) != 1 {
		t.Errorf("members %+v after resuming, want cp0 alone", list)
	}
}

// The join reports when its learner did not catch up in time, and tries again.
func TestJoinReportsPromoteTimeout(t *testing.T) {
	s, _, _ := joiningNode(t)
	k := s.k
	k.timing.PromoteTimeout = 300 * time.Millisecond
	k.startLoops()
	testwait.Eventually(t, "the timeout's state", func() bool {
		return strings.Contains(s.Status(t).State, "did not catch up with the leader within 300ms; trying again")
	})
}

// clusterAnswers tells three cases apart: an API server of the share's CA, one of another CA, which
// refuses a bootstrap, and no answer, which the first bootstrap behind a VIP needs.
func TestClusterAnswers(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	own := kpki.Secrets{CA: pki.CertKey{Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))}}
	other := kubernetestest.Secrets(t, k8s.KindControlPlane, "n1")
	closed := httptest.NewUnstartedServer(nil)
	closedURL := "https://" + closed.Listener.Addr().String()
	closed.Listener.Close()
	ctx := context.Background()
	if answers, err := clusterAnswers(ctx, k8s.Cluster{Endpoint: srv.URL}, own); !answers || err != nil {
		t.Errorf("an API server of the share's CA: %v, %v; want true", answers, err)
	}
	answers, err := clusterAnswers(ctx, k8s.Cluster{Endpoint: srv.URL}, other)
	if _, ok := errors.AsType[foreignCAError](err); answers || !ok || !strings.Contains(err.Error(), "an API server of another CA answers at "+srv.URL) {
		t.Errorf("an API server of another CA: %v, %v; want a refusal", answers, err)
	}
	if answers, err := clusterAnswers(ctx, k8s.Cluster{Endpoint: closedURL}, other); answers || err != nil {
		t.Errorf("no API server: %v, %v; want false", answers, err)
	}
	// For an endpoint with a host name, the address is dialled and the certificate is verified for
	// the host. The test server's certificate includes example.com, which is never resolved.
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	named := k8s.Cluster{Endpoint: "https://example.com:" + strconv.Itoa(port), EndpointAddresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
	if answers, err := clusterAnswers(ctx, named, own); !answers || err != nil {
		t.Errorf("an endpoint with a host: %v, %v; want true through its address", answers, err)
	}
}

// A bootstrap refuses while an API server of another CA answers at the endpoint.
func TestBootstrapRefusedWhileAnotherCAAnswers(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	k.hooks.ClusterAnswers = func(_ context.Context, c k8s.Cluster, _ kpki.Secrets) (bool, error) {
		return false, foreignCAError{endpoint: c.Endpoint, err: errors.New("x509: certificate signed by unknown authority")}
	}
	_, err := s.Bootstrap(context.Background())
	if err == nil || !strings.Contains(err.Error(), "an API server of another CA answers at https://192.168.100.11:6443") {
		t.Errorf("bootstrap: %v", err)
	}
	if exists(k.state.Pin()) || exists(k.state.BootstrappedMarker()) {
		t.Error("a refused bootstrap pinned or marked the node")
	}
}
