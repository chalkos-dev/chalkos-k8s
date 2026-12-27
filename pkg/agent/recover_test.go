package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd/etcdtest"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// etcdProcess is the etcd of a test node: a real member or a fakeEtcd.
type etcdProcess interface {
	// Restart starts etcd with its data. force is --force-new-cluster.
	Restart(force bool) error
	Stop()
}

// nodeRuntime stands in for the node's kubelet and containerd. Only etcd runs in it. It behaves like
// a kubelet that has not read its pods from an API server since it started: it starts a static pod
// that does not run, but neither stops one nor replaces it when its manifest changes. A pod that is
// stopped while the kubelet still knows it is started again.
type nodeRuntime struct {
	t         *testing.T
	manifests string
	etcd      etcdProcess

	mu sync.Mutex
	// calls are the calls of the agent and the starts of etcd, in order.
	calls []string
	// running is set while etcd's container runs, and forced if it has --force-new-cluster. known is
	// set while the kubelet knows its pod.
	running, forced, known bool
	// paused keeps the kubelet from starting etcd.
	paused bool
	// onStop, if set, runs in StopStaticPods before the pods stop. If it fails, they keep running.
	onStop func(ctx context.Context) error
}

// runNode gives the node s a kubelet and a containerd that run etcd. etcd already runs.
func runNode(t *testing.T, s *testNode, process etcdProcess) *nodeRuntime {
	t.Helper()
	k := s.k
	n := &nodeRuntime{t: t, manifests: k.state.Manifests(), etcd: process, running: true, known: true}
	k.hooks.RestartKubelet = n.restartKubelet
	k.hooks.StopStaticPods = n.stopStaticPods
	k.hooks.EtcdStopped = n.etcdStopped
	k.hooks.EndpointReady = func(context.Context, k8s.Cluster, kpki.Secrets) bool { return false }
	k.timing.Poll = 10 * time.Millisecond
	ended := make(chan struct{})
	var kubelet sync.WaitGroup
	kubelet.Go(func() {
		for {
			select {
			case <-ended:
				return
			case <-time.After(5 * time.Millisecond):
				n.sync()
			}
		}
	})
	t.Cleanup(func() {
		close(ended)
		kubelet.Wait()
	})
	return n
}

// sync starts etcd if it should run and does not.
func (n *nodeRuntime) sync() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running || n.paused {
		return
	}
	manifest, err := os.ReadFile(filepath.Join(n.manifests, "etcd.json"))
	if err != nil && !n.known {
		return
	}
	force := strings.Contains(string(manifest), "--force-new-cluster")
	call := "start etcd"
	if force {
		call = fmt.Sprintf("force etcd with %v", n.written())
	}
	n.calls = append(n.calls, call)
	n.running, n.known, n.forced = true, true, force
	if err := n.etcd.Restart(force); err != nil {
		n.t.Errorf("%s: %v", call, err)
	}
}

// written returns the names of the manifests on disk.
func (n *nodeRuntime) written() []string {
	entries, err := os.ReadDir(n.manifests)
	if err != nil {
		n.t.Error(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (n *nodeRuntime) restartKubelet(ctx context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	written := n.written()
	n.calls = append(n.calls, fmt.Sprintf("restart the kubelet with %v", written))
	n.known = slices.Contains(written, "etcd.json")
	return ctx.Err()
}

func (n *nodeRuntime) stopStaticPods(ctx context.Context) error {
	n.mu.Lock()
	n.calls = append(n.calls, "stop the pods")
	onStop := n.onStop
	n.mu.Unlock()
	if onStop != nil {
		if err := onStop(ctx); err != nil {
			return err
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.etcd.Stop()
	n.running = false
	return ctx.Err()
}

func (n *nodeRuntime) etcdStopped(context.Context, k8s.Cluster) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, "check that etcd stopped")
	if n.running {
		return errors.New("etcd still listens")
	}
	return nil
}

func (n *nodeRuntime) forcedEtcdRuns() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.running && n.forced
}

func (n *nodeRuntime) called() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.calls)
}

// Calls that a nodeRuntime records.
var (
	// stopCalls stop the control plane.
	stopCalls = []string{"restart the kubelet with []", "stop the pods", "check that etcd stopped"}
	// recoverCalls are those of a whole recovery.
	recoverCalls = slices.Concat(stopCalls, []string{"force etcd with [etcd.json]"}, stopCalls, []string{"start etcd"})
)

// wantCalls waits until etcd started again and checks the calls since the first ones.
func (n *nodeRuntime) wantCalls(first int, want []string) {
	n.t.Helper()
	testwait.Eventually(n.t, "the kubelet to start etcd again", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.running
	})
	if calls := n.called()[first:]; !slices.Equal(calls, want) {
		n.t.Errorf("calls %q, want %q", calls, want)
	}
}

// fakeClusterID is the ID of the cluster of a fakeEtcd. The agent has to print its leading zero, as the
// node's status does.
const fakeClusterID = 0x0f3a1c62d0e94b17

// fakeEtcd stands in for the node's etcd member. Without a quorum it refuses to list the members to
// clients at once, where etcd keeps them waiting. TestEtcdRecover uses a real member.
type fakeEtcd struct {
	etcdserverpb.UnimplementedClusterServer
	etcdserverpb.UnimplementedMaintenanceServer

	mu        sync.Mutex
	stopped   bool
	clusterID uint64
	members   []etcd.Member
	quorum    bool
	leader    uint64
	// onMemberList, if set, runs when a client asks for the members.
	onMemberList func()
	// onForce, if set, runs after etcd was started with --force-new-cluster.
	onForce func()
}

func (f *fakeEtcd) Restart(force bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = false
	if force {
		f.members, f.quorum = f.members[:1], true
		if f.onForce != nil {
			f.onForce()
		}
	}
	return nil
}

func (f *fakeEtcd) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
}

// ServeHTTP answers at the peer port.
func (f *fakeEtcd) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	list := []map[string]any{}
	for _, m := range f.members {
		list = append(list, map[string]any{"id": m.ID, "name": m.Name, "peerURLs": m.PeerURLs, "clientURLs": m.ClientURLs, "isLearner": m.Learner})
	}
	w.Header().Set("X-Etcd-Cluster-ID", fmt.Sprintf("%x", f.clusterID))
	_ = json.NewEncoder(w).Encode(list)
}

func (f *fakeEtcd) MemberList(context.Context, *etcdserverpb.MemberListRequest) (*etcdserverpb.MemberListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onMemberList != nil {
		f.onMemberList()
	}
	if f.stopped || !f.quorum {
		return nil, status.Error(codes.FailedPrecondition, "no quorum")
	}
	resp := &etcdserverpb.MemberListResponse{Header: &etcdserverpb.ResponseHeader{ClusterId: f.clusterID}}
	for _, m := range f.members {
		resp.Members = append(resp.Members, &etcdserverpb.Member{ID: m.ID, Name: m.Name, PeerURLs: m.PeerURLs, ClientURLs: m.ClientURLs, IsLearner: m.Learner})
	}
	return resp, nil
}

func (f *fakeEtcd) Status(context.Context, *etcdserverpb.StatusRequest) (*etcdserverpb.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &etcdserverpb.StatusResponse{Header: &etcdserverpb.ResponseHeader{ClusterId: f.clusterID}, Leader: f.leader}, nil
}

// serveFakeEtcd serves f with certificates of the etcd CA, and returns its client and peer URLs. The
// peer port asks for a client certificate, as etcd's does.
func serveFakeEtcd(t *testing.T, f *fakeEtcd, ca pki.CertKey) (clientURL, peerURL string) {
	t.Helper()
	leaf, err := pki.IssueLeaf(ca, pki.Leaf{CommonName: "n1", IPs: []net.IP{net.IPv4(127, 0, 0, 1)}, Server: true}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair([]byte(leaf.Certificate), []byte(leaf.Key))
	if err != nil {
		t.Fatal(err)
	}
	clients, err := pki.BundlePool(ca.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: clients, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	peer := httptest.NewUnstartedServer(f)
	peer.TLS = tlsConfig.Clone()
	peer.StartTLS()
	t.Cleanup(peer.Close)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)))
	etcdserverpb.RegisterClusterServer(srv, f)
	etcdserverpb.RegisterMaintenanceServer(srv, f)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)
	return "https://" + listener.Addr().String(), peer.URL
}

// bootstrappedNode returns the bootstrapped control plane n1 with its static pods and some etcd data.
func bootstrappedNode(t *testing.T) *testNode {
	t.Helper()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	p := s.k.state
	if err := p.WritePin([]netip.Addr{netip.MustParseAddr("192.168.100.11")}); err != nil {
		t.Fatal(err)
	}
	write(t, p.BootstrappedMarker(), "")
	write(t, p.EtcdInitialisedMarker(), "")
	write(t, filepath.Join(p.EtcdData, "member", "snap", "db"), "")
	if err := p.RenderStaticPods(); err != nil {
		t.Fatal(err)
	}
	return s
}

// lastNode returns the control plane n1, the last of a cluster whose members cp2 and cp3 are off. Its
// etcd is a fakeEtcd without a quorum.
func lastNode(t *testing.T) (*testNode, *fakeEtcd, *nodeRuntime) {
	t.Helper()
	s := bootstrappedNode(t)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeEtcd{clusterID: fakeClusterID, members: []etcd.Member{
		{ID: 0x1a, Name: "n1", PeerURLs: []string{"https://192.168.100.11:2380"}, ClientURLs: []string{"https://192.168.100.11:2379"}},
		{ID: 0x2b, Name: "cp2", PeerURLs: []string{etcdtest.UnusedURL(t)}, ClientURLs: []string{etcdtest.UnusedURL(t)}},
		{ID: 0x3c, Name: "cp3", PeerURLs: []string{etcdtest.UnusedURL(t)}, ClientURLs: []string{etcdtest.UnusedURL(t)}},
	}}
	s.k.o.LocalEtcd, s.k.o.LocalEtcdPeer = serveFakeEtcd(t, f, *share.EtcdCA)
	return s, f, runNode(t, s, f)
}

// recoverWithin asks the node to recover etcd and waits for the answer.
func recoverWithin(s *testNode, timeout time.Duration, lost ...string) (RecoverAnswer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return agentOf(s).EtcdRecover(ctx, lost)
}

// manifestsOf returns the node's static pods by file name. A recovery may write or remove them in the
// meantime, so it skips temporary files and those that are gone.
func manifestsOf(t *testing.T, s *testNode) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(s.k.state.Manifests(), "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{}
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		contents[filepath.Base(path)] = string(content)
	}
	return contents
}

// checkNormalPods checks that all static pods are on disk as they were in before, which has none with
// --force-new-cluster, and that nothing holds the locks of a recovery.
func checkNormalPods(t *testing.T, s *testNode, before map[string]string) {
	t.Helper()
	if len(before) != 4 || strings.Contains(before["etcd.json"], "force-new-cluster") {
		t.Fatalf("static pods before the recovery: %v", slices.Sorted(maps.Keys(before)))
	}
	if after := manifestsOf(t, s); !maps.Equal(after, before) {
		t.Errorf("static pods %v, forced %v; want the four from before", slices.Sorted(maps.Keys(after)), strings.Contains(after["etcd.json"], "force-new-cluster"))
	}
	// The recovery gives its answer just before it releases the lock.
	testwait.Eventually(t, "the recovery to release the membership lock", s.k.membership.TryLock)
	s.k.membership.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := s.k.state.LockPKI(ctx)
	if err != nil {
		t.Fatalf("the lock on the control plane's files: %v", err)
	}
	unlock()
}

// The last control plane of a cluster recovers its etcd: afterwards it is the only member, with the
// member ID, the cluster ID and the data from before, and its static pods are the same as before. cp2
// was a running member, and the third voter never started.
func TestEtcdRecover(t *testing.T) {
	t.Parallel()
	s, cli, members := memberNode(t, "cp2")
	k, n1 := s.k, members["n1"]
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := cli.Put(ctx, "/registry/configmaps/default/kept", "before the loss"); err != nil {
		t.Fatal(err)
	}
	var added uint64
	// etcd adds no member while cp2 is still out of touch.
	if err := poll.UntilDone(ctx, "the third voter", 50*time.Millisecond, func(ctx context.Context) error {
		resp, err := cli.MemberAdd(ctx, []string{etcdtest.UnusedURL(t)})
		if err == nil {
			added = resp.Member.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	list, err := cli.MemberList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clusterID, ids := list.Header.ClusterId, map[string]uint64{}
	for _, m := range list.Members {
		ids[m.Name] = m.ID
	}
	members["cp2"].Stop()
	// Without a quorum etcd serves no client, as after a reboot of the node.
	if err := n1.Restart(false); err != nil {
		t.Fatal(err)
	}
	k.o.LocalEtcdPeer = n1.PeerURL
	node := runNode(t, s, n1)
	before := manifestsOf(t, s)

	third := fmt.Sprintf("%x", added)
	got, err := recoverWithin(s, 2*time.Minute, third, "cp2")
	if err != nil {
		t.Fatal(err)
	}
	if got.ClusterID != fmt.Sprintf("%016x", clusterID) || got.Member.Name != "n1" || got.Member.ID != fmt.Sprintf("%x", ids["n1"]) || !got.Member.Leader || got.Member.Learner {
		t.Errorf("answer %+v, want n1 %x in cluster %x", got, ids["n1"], clusterID)
	}
	removed := map[string]string{}
	for _, m := range got.Removed {
		removed[m.ID] = m.Name
	}
	if want := map[string]string{third: "", fmt.Sprintf("%x", ids["cp2"]): "cp2"}; !maps.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	node.wantCalls(0, recoverCalls)
	checkNormalPods(t, s, before)

	list, err = cli.MemberList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Members) != 1 || list.Members[0].ID != ids["n1"] || list.Members[0].IsLearner || list.Header.ClusterId != clusterID {
		t.Errorf("etcd %x has %v, want the voter %x in %x", list.Header.ClusterId, list.Members, ids["n1"], clusterID)
	}
	if kv, err := cli.Get(ctx, "/registry/configmaps/default/kept"); err != nil || len(kv.Kvs) != 1 || string(kv.Kvs[0].Value) != "before the loss" {
		t.Errorf("the key from before the loss: %v, %v", kv, err)
	}
	if _, err := cli.Put(ctx, "/registry/configmaps/default/new", "after"); err != nil {
		t.Errorf("a write after the recovery: %v", err)
	}
}

// Each check refuses a recovery with its reason, or with a temporary error that chalkctl retries. It
// then leaves the control plane alone.
func TestEtcdRecoverRefuses(t *testing.T) {
	t.Parallel()
	both := []string{"cp2", "cp3"}
	for name, tc := range map[string]struct {
		change func(t *testing.T, s *testNode, f *fakeEtcd)
		lost   []string
		// reason is empty for a temporary error.
		reason, want string
	}{
		"a worker": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			c, err := k8s.ReadCluster(s.k.state.Cluster)
			if err != nil {
				t.Fatal(err)
			}
			c.Kind = k8s.KindWorker
			write(t, s.k.state.Cluster, kubetest.JSON(t, c))
		}, both, ReasonNotControlPlane, "the node is a worker"},
		"left etcd": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			if err := s.k.state.MarkLeft(time.Now()); err != nil {
				t.Fatal(err)
			}
		}, both, ReasonLeftEtcd, "the node left etcd"},
		"never bootstrapped": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			if err := os.Remove(s.k.state.BootstrappedMarker()); err != nil {
				t.Fatal(err)
			}
		}, both, ReasonNotEtcdMember, "the node is not an etcd member"},
		"joining": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			if err := os.Remove(s.k.state.BootstrappedMarker()); err != nil {
				t.Fatal(err)
			}
			write(t, s.k.state.JoiningMarker(), "https://192.168.100.11:6443\n")
		}, both, ReasonNotEtcdMember, "the node is not an etcd member"},
		"etcd's data is missing": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			if err := os.RemoveAll(filepath.Join(s.k.state.EtcdData, "member")); err != nil {
				t.Fatal(err)
			}
		}, both, ReasonNotEtcdMember, "recover etcd on another control plane"},
		"the preparation runs": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			if err := os.Remove(s.k.state.PreparedMarker()); err != nil {
				t.Fatal(err)
			}
		}, both, "", "not prepared yet"},
		"force-new-cluster in extraArgs": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			c, err := k8s.ReadCluster(s.k.state.Cluster)
			if err != nil {
				t.Fatal(err)
			}
			c.ExtraArgs = map[string]map[string]string{"etcd": {"force_new_cluster": "false"}}
			write(t, s.k.state.Cluster, kubetest.JSON(t, c))
		}, both, ReasonRefused, "remove force_new_cluster from etcd's extraArgs first"},
		"etcd is silent": {func(t *testing.T, s *testNode, f *fakeEtcd) { f.Stop() }, both, "", "this node's etcd does not answer"},
		"no pinned address": {func(t *testing.T, s *testNode, _ *fakeEtcd) {
			s.k.o.LocalEtcdPeer = ""
			if err := os.Remove(s.k.state.Pin()); err != nil {
				t.Fatal(err)
			}
		}, both, "", "no pinned address"},
		"the own member was removed": {func(_ *testing.T, _ *testNode, f *fakeEtcd) { f.members = f.members[1:] },
			both, ReasonNotEtcdMember, "etcd has no member of this node any more"},
		"the own member is a learner": {func(_ *testing.T, _ *testNode, f *fakeEtcd) { f.members[0].Learner = true },
			both, ReasonLearner, "is a learner"},
		"the only member": {func(_ *testing.T, _ *testNode, f *fakeEtcd) { f.members, f.quorum = f.members[:1], true },
			both, ReasonOwnMember, "there is nothing to recover"},
		"etcd answers with a quorum": {func(_ *testing.T, _ *testNode, f *fakeEtcd) { f.quorum = true },
			both, ReasonQuorum, "chalkctl k8s etcd-remove-member"},
		"etcd has a leader": {func(_ *testing.T, _ *testNode, f *fakeEtcd) { f.leader = 0x2b },
			both, ReasonQuorum, "etcd still has a quorum"},
		"a member answers at its peer URL": {func(t *testing.T, _ *testNode, f *fakeEtcd) { f.members[1].PeerURLs = []string{etcdtest.Silent(t)} },
			both, ReasonMemberAnswers, "the etcd member cp2 still answers"},
		"a member answers at its client URL": {func(t *testing.T, _ *testNode, f *fakeEtcd) { f.members[2].ClientURLs = []string{etcdtest.Silent(t)} },
			both, ReasonMemberAnswers, "the etcd member cp3 still answers"},
		"an API server is ready": {func(_ *testing.T, s *testNode, _ *fakeEtcd) {
			s.k.hooks.EndpointReady = func(context.Context, k8s.Cluster, kpki.Secrets) bool { return true }
		}, both, ReasonMemberAnswers, "an API server is ready at https://192.168.100.11:6443"},
		"a member that is not lost": {nil, []string{"cp2"}, ReasonLostMembers, "--lost cp2,cp3"},
		"no member is lost":         {nil, nil, ReasonLostMembers, "--lost cp2,cp3"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, f, node := lastNode(t)
			if tc.change != nil {
				tc.change(t, s, f)
			}
			before := files(t, s.k.state.Manifests())
			_, err := recoverWithin(s, time.Minute, tc.lost...)
			r, isRefused := errors.AsType[*Refusal](err)
			if err == nil || !strings.Contains(err.Error(), tc.want) || isRefused != (tc.reason != "") || isRefused && r.Reason != tc.reason {
				t.Errorf("%v (%+v), want reason %q and %q", err, r, tc.reason, tc.want)
			}
			if after := files(t, s.k.state.Manifests()); !maps.Equal(before, after) || len(after) != 5 {
				t.Errorf("the static pods changed: %v, then %v", before, after)
			}
			if calls := node.called(); len(calls) != 0 || s.k.recovering != nil {
				t.Errorf("a recovery started: %q", calls)
			}
			if !s.k.membership.TryLock() {
				t.Fatal("the refused recovery kept the membership lock")
			}
			s.k.membership.Unlock()
		})
	}
}

// A leave, a join or a bootstrap holds the membership lock. A recovery does not start beside it, but
// can be tried again.
func TestEtcdRecoverDuringAnotherChange(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	s.k.membership.Lock()
	defer s.k.membership.Unlock()
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err == nil || isRefusal(err, ReasonRefused) || !strings.Contains(err.Error(), "membership is changing") {
		t.Errorf("a recovery during a leave: %v", err)
	}
	if calls := node.called(); len(calls) != 0 {
		t.Errorf("a recovery started: %q", calls)
	}
}

// If a request ends while the checks run, they may not have seen a member that answers. No recovery
// starts then.
func TestEtcdRecoverChecksCutShort(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cut  func(s *testNode, f *fakeEtcd, cancel context.CancelFunc)
		want string
	}{
		"the check for a quorum": {func(_ *testNode, f *fakeEtcd, cancel context.CancelFunc) { f.onMemberList = cancel }, "check that etcd has no quorum"},
		"the check for the lost members": {func(s *testNode, _ *fakeEtcd, cancel context.CancelFunc) {
			s.k.hooks.EndpointReady = func(context.Context, k8s.Cluster, kpki.Secrets) bool { cancel(); return false }
		}, "check that the other etcd members are gone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, f, node := lastNode(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.cut(s, f, cancel)
			_, err := agentOf(s).EtcdRecover(ctx, []string{"cp2", "cp3"})
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want %q", err, tc.want)
			}
			if calls := node.called(); len(calls) != 0 || s.k.recovering != nil {
				t.Errorf("a recovery started: %q", calls)
			}
		})
	}
}

// --lost has to name every other member and nothing else, each by its name or ID. A member that never
// started has no name.
func TestCheckLost(t *testing.T) {
	others := []etcd.Member{{ID: 0x2b, Name: "cp2"}, {ID: 0x3c}}
	for name, tc := range map[string]struct {
		lost []string
		ok   bool
	}{
		"by name and ID":     {[]string{"cp2", "3c"}, true},
		"by ID":              {[]string{"3c", "2b"}, true},
		"by name and own ID": {[]string{"cp2", "2b", "3c"}, true},
		"none":               {nil, false},
		"one is missing":     {[]string{"cp2"}, false},
		"one too many":       {[]string{"cp2", "3c", "n1"}, false},
		"a mistyped name":    {[]string{"cp3", "3c"}, false},
		// chalkctl passes an empty name for --lost cp2, with a comma at the end.
		"an empty name":                 {[]string{"cp2", ""}, false},
		"IDs as etcd-remove-member has": {[]string{"0000000000000002B", "003C"}, true},
	} {
		err := checkLost(others, tc.lost)
		if tc.ok && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !tc.ok && (!refused(err, ReasonLostMembers) || !strings.Contains(err.Error(), "--lost cp2,3c")) {
			t.Errorf("%s: %v, want a refusal that names the members", name, err)
		}
	}
}

// Each entry of --lost confirms one member. A name that two members have therefore does not confirm
// both, and one that is another member's ID does not confirm that one too. The refusal lists what the
// command accepts.
func TestCheckLostConfirmsOneMemberEach(t *testing.T) {
	for name, tc := range map[string]struct {
		others   []etcd.Member
		lost     []string
		accepted string
	}{
		"a name twice":            {[]etcd.Member{{ID: 0x2b, Name: "cp2"}, {ID: 0x3c, Name: "cp2"}}, []string{"cp2"}, "2b,3c"},
		"a name twice and one ID": {[]etcd.Member{{ID: 0x2b, Name: "cp2"}, {ID: 0x3c, Name: "cp2"}}, []string{"cp2", "3c"}, "2b,3c"},
		"a name that is an ID":    {[]etcd.Member{{ID: 0x2b, Name: "3c"}, {ID: 0x3c, Name: "cp3"}}, []string{"3c"}, "3c,cp3"},
	} {
		if err := checkLost(tc.others, tc.lost); !refused(err, ReasonLostMembers) || !strings.HasSuffix(err.Error(), "--lost "+tc.accepted) {
			t.Errorf("%s: %v, want a refusal that asks for %s", name, err, tc.accepted)
		}
		if err := checkLost(tc.others, strings.Split(tc.accepted, ",")); err != nil {
			t.Errorf("%s: %v for the list from the refusal", name, err)
		}
	}
}

// holdStop makes the recovery wait in StopStaticPods. entered is closed once it does, and release
// lets it go on with the result err.
func (n *nodeRuntime) holdStop() (entered <-chan struct{}, release func(err error)) {
	waiting, result := make(chan struct{}), make(chan error, 1)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.onStop = func(ctx context.Context) error {
		n.mu.Lock()
		n.onStop = nil
		n.mu.Unlock()
		close(waiting)
		select {
		case err := <-result:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return waiting, func(err error) { result <- err }
}

// startRecovery asks for a recovery, waits until it is stopping the control plane and ends the
// request. release lets the recovery go on.
func startRecovery(t *testing.T, s *testNode, node *nodeRuntime) (release func(err error)) {
	t.Helper()
	entered, release := node.holdStop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := make(chan error, 1)
	go func() {
		_, err := agentOf(s).EtcdRecover(ctx, []string{"cp2", "cp3"})
		asked <- err
	}()
	select {
	case <-entered:
	case err := <-asked:
		t.Fatalf("the recovery did not start: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the recovery did not reach the stop of the control plane")
	}
	cancel()
	checkRunning(t, <-asked)
	return release
}

// checkRunning checks that err is the temporary error with the step of a recovery that is stopping
// the control plane.
func checkRunning(t *testing.T, err error) {
	t.Helper()
	if _, isRefused := errors.AsType[*Refusal](err); err == nil || isRefused || err.Error() != "the node is recovering etcd: stopping the control plane" {
		t.Errorf("a request during the recovery: %v, want a temporary error with its step", err)
	}
}

// A recovery goes on when its request ends. The next request for the same members waits for it, and
// one for other members is refused. Meanwhile the node is busy, its status has the step, and nothing
// else renders the static pods or changes the membership. A request that comes after the end gets the
// answer that the earlier ones missed.
func TestEtcdRecoverAttaches(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	before := manifestsOf(t, s)
	release := startRecovery(t, s, node)

	_, err := recoverWithin(s, 50*time.Millisecond, "cp3", "cp2", "cp3")
	checkRunning(t, err)
	if _, err := recoverWithin(s, time.Minute, "cp2"); !refused(err, ReasonLostMembers) || !strings.Contains(err.Error(), "already recovering etcd without cp2 and cp3") {
		t.Errorf("a request with another list: %v", err)
	}
	if busy := agentOf(s).Busy(); busy != "the node is recovering etcd: stopping the control plane" {
		t.Errorf("busy %q", busy)
	}
	if st := s.Status(t); st.State != "bootstrapped: recovering etcd: stopping the control plane" || st.Phase != PhaseBootstrapped {
		t.Errorf("status %q in phase %q", st.State, st.Phase)
	}
	if err := s.k.state.RefreshStaticPods(); err != nil {
		t.Fatal(err)
	}
	if pods := manifestsOf(t, s); len(pods) != 0 {
		t.Errorf("the static pods %v were rendered during the recovery", slices.Sorted(maps.Keys(pods)))
	}
	if s.k.membership.TryLock() {
		s.k.membership.Unlock()
		t.Error("the recovery does not hold the membership lock")
	}

	release(nil)
	first, err := recoverWithin(s, time.Minute, "cp2", "cp3")
	if err != nil {
		t.Fatal(err)
	}
	if first.ClusterID != "0f3a1c62d0e94b17" || first.Member.ID != "1a" || len(first.Removed) != 2 || first.Removed[0].Name != "cp2" || first.Removed[1].Name != "cp3" {
		t.Errorf("answer %+v", first)
	}
	node.wantCalls(0, recoverCalls)
	checkNormalPods(t, s, before)
	if busy := agentOf(s).Busy(); busy != "" {
		t.Errorf("busy %q after the recovery", busy)
	}
	if state := s.Status(t).State; state != "bootstrapped" {
		t.Errorf("state %q after the recovery", state)
	}

	again, err := recoverWithin(s, time.Minute, "cp2", "cp3")
	if err != nil || again.ClusterID != first.ClusterID || len(again.Removed) != 2 {
		t.Errorf("a request after the end: %+v, %v, want the answer %+v", again, err, first)
	}
	if _, err := recoverWithin(s, time.Minute, "cp4"); !refused(err, ReasonOwnMember) {
		t.Errorf("a request with another list after the end: %v", err)
	}
	node.wantCalls(0, recoverCalls)
}

// A recovery that failed starts the control plane again. The next request gets its error as a
// refusal, so that chalkctl does not start over on its own, and the one after that starts a new
// recovery.
func TestEtcdRecoverReportsAFailureOnce(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	before := manifestsOf(t, s)
	release := startRecovery(t, s, node)
	release(errors.New("containerd does not answer"))
	failed := s.k.recovering
	<-failed.done
	fallback := slices.Concat(stopCalls[:2], stopCalls, []string{"start etcd"})
	node.wantCalls(0, fallback)
	checkNormalPods(t, s, before)

	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); !refused(err, ReasonRecoveryFailed) || !strings.Contains(err.Error(), "stop the control plane: containerd does not answer") {
		t.Errorf("the first request after the failure: %v", err)
	} else if strings.Contains(err.Error(), "already have removed") {
		t.Errorf("%v, although etcd was not forced", err)
	}
	// This node runs no loops, so only the recovery can have started the control plane's.
	checkControlPlaneStarts(t, s)
	node.wantCalls(0, fallback)
	if busy := agentOf(s).Busy(); busy != "" {
		t.Errorf("busy %q after the failure", busy)
	}
	if got, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err != nil || len(got.Removed) != 2 {
		t.Errorf("the second request after the failure: %+v, %v", got, err)
	}
	node.wantCalls(len(fallback), recoverCalls)
	checkNormalPods(t, s, before)
}

// Nobody may have waited for a failure from long ago, so a new request starts a new recovery.
func TestEtcdRecoverForgetsAnOldFailure(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	s.k.recovering = &etcdRecovery{lost: []string{"cp2", "cp3"}, done: make(chan struct{}), err: refuse(ReasonRecoveryFailed, "old"), ended: time.Now().Add(-2 * recoverReported)}
	close(s.k.recovering.done)
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err != nil {
		t.Errorf("a request long after a failure: %v", err)
	}
	node.wantCalls(0, recoverCalls)
}

// If the forced etcd is not the cluster from before with this node as its only voter, the recovery
// fails and the control plane starts again without the flag.
func TestEtcdRecoverChecksTheForcedEtcd(t *testing.T) {
	t.Parallel()
	for name, onForce := range map[string]func(f *fakeEtcd){
		"another member": func(f *fakeEtcd) { f.members = f.members[:2] },
		"another ID":     func(f *fakeEtcd) { f.members[0].ID = 0x4d },
		"a learner":      func(f *fakeEtcd) { f.members[0].Learner = true },
		"other cluster":  func(f *fakeEtcd) { f.clusterID++ },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, f, node := lastNode(t)
			f.onForce = func() { onForce(f) }
			before := manifestsOf(t, s)
			if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); !refused(err, ReasonRecoveryFailed) || !strings.Contains(err.Error(), "want only n1 in etcd 0f3a1c62d0e94b17") {
				t.Errorf("%v, want a failed recovery", err)
			}
			node.wantCalls(0, recoverCalls)
			checkNormalPods(t, s, before)
			// etcd removed the others when it started, although the recovery failed.
			if msg := s.k.recovering.err.Error(); !strings.Contains(msg, "start etcd with this node as its only member") || !strings.Contains(msg, "etcd may already have removed cp2") || !strings.Contains(msg, "never start their old disks") {
				t.Errorf("the failure %q does not say that the others may be removed", msg)
			}
		})
	}
}

// Once the API server runs again, a control plane can join before the recovery saw etcd answer. That
// is no failure.
func TestEtcdRecoverWhileAnotherJoins(t *testing.T) {
	t.Parallel()
	s, f, node := lastNode(t)
	stops := 0
	node.onStop = func(context.Context) error {
		if stops++; stops == 2 {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.members = append(f.members, etcd.Member{ID: 0x5e, Name: "cp2", Learner: true})
		}
		return nil
	}
	if got, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err != nil || len(got.Removed) != 2 {
		t.Errorf("the recovery while cp2 joins again: %+v, %v", got, err)
	}
	node.wantCalls(0, recoverCalls)
}

// If the static pods cannot be written again after a failure, the control plane is stopped. The
// operator has to learn that, also when the recovery was refused.
func TestEtcdRecoverCannotStartAgain(t *testing.T) {
	t.Parallel()
	s, f, node := lastNode(t)
	peer, err := url.Parse(f.members[1].PeerURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	node.onStop = func(context.Context) error {
		listener, err := net.Listen("tcp", peer.Host)
		if err != nil {
			return err
		}
		t.Cleanup(func() { listener.Close() })
		return os.RemoveAll(s.k.state.PKI)
	}
	_, err = recoverWithin(s, time.Minute, "cp2", "cp3")
	if !refused(err, ReasonRecoveryFailed) || !strings.Contains(err.Error(), "the etcd member cp2 still answers") || !strings.Contains(err.Error(), "the node's control plane is stopped") {
		t.Errorf("%v, want a failed recovery with both causes", err)
	}
}

// If the forced etcd cannot be stopped, it may already have removed the others, and the operator has to
// learn that. The same goes for static pods that cannot be written after that.
func TestEtcdRecoverFailsAfterTheForcedEtcd(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		second func(s *testNode) error
		want   []string
	}{
		"the stop fails": {func(*testNode) error { return errors.New("containerd is off") },
			[]string{"stop the control plane: containerd is off", "etcd may already have removed cp2", "never start their old disks"}},
		"the static pods cannot be written": {func(s *testNode) error { return os.RemoveAll(s.k.state.PKI) },
			[]string{"etcd has this node as its only member now, but its control plane did not start"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _, node := lastNode(t)
			// The loop that the failure starts would replace the forced etcd.
			s.k.stopped = true
			stops := 0
			node.onStop = func(context.Context) error {
				if stops++; stops == 2 {
					return tc.second(s)
				}
				return nil
			}
			_, err := recoverWithin(s, time.Minute, "cp2", "cp3")
			if !refused(err, ReasonRecoveryFailed) {
				t.Fatalf("%v, want a failed recovery", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%v, want %q", err, want)
				}
			}
		})
	}
}

// While the forced etcd cannot be stopped, no static pod is written, because a control plane that joins
// would be removed by that etcd's next start. The node stays busy and no renewal starts, until the
// control plane's loop has stopped it and starts the usual pods.
func TestEtcdRecoverCannotStopTheForcedEtcd(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(s *testNode, node *nodeRuntime, broken func() bool){
		"etcd still listens": func(s *testNode, node *nodeRuntime, broken func() bool) {
			// etcd's container is gone by the time this is asked, so it remembers the forced one.
			var listens atomic.Bool
			node.onStop = func(context.Context) error {
				node.mu.Lock()
				defer node.mu.Unlock()
				listens.Store(listens.Load() || node.forced)
				return nil
			}
			s.k.hooks.EtcdStopped = func(ctx context.Context, c k8s.Cluster) error {
				if listens.Load() && broken() {
					return errors.New("etcd still listens")
				}
				return node.etcdStopped(ctx, c)
			}
		},
		"containerd is off": func(_ *testNode, node *nodeRuntime, broken func() bool) {
			node.onStop = func(context.Context) error {
				if broken() {
					return errors.New("containerd is off")
				}
				return nil
			}
		},
		"the kubelet does not restart": func(s *testNode, node *nodeRuntime, broken func() bool) {
			s.k.hooks.RestartKubelet = func(ctx context.Context) error {
				if broken() {
					return errors.New("the kubelet is stuck")
				}
				return node.restartKubelet(ctx)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _, node := lastNode(t)
			before := manifestsOf(t, s)
			var repaired atomic.Bool
			breaks(s, node, func() bool {
				forced, err := s.k.state.ForcedEtcd()
				return err == nil && forced && !repaired.Load()
			})
			// This test calls what the loop does.
			s.k.stopped = true
			_, err := recoverWithin(s, time.Minute, "cp2", "cp3")
			if !refused(err, ReasonRecoveryFailed) || !strings.Contains(err.Error(), "never start their old disks") || !strings.Contains(err.Error(), "the node's control plane is stopped until the agent has stopped the etcd with --force-new-cluster") {
				t.Errorf("%v, want a failed recovery that says so", err)
			}
			checkStopped := func(when string) {
				t.Helper()
				if pods := manifestsOf(t, s); len(pods) != 0 {
					t.Errorf("%s: wrote %v", when, slices.Sorted(maps.Keys(pods)))
				}
				if busy := agentOf(s).Busy(); !strings.Contains(busy, "starting etcd without --force-new-cluster") {
					t.Errorf("%s: busy %q", when, busy)
				}
				if due, _, err := s.k.controlPlaneDue(time.Now()); err != nil || due {
					t.Errorf("%s: a renewal is due: %v, %v", when, due, err)
				}
			}
			// The recovery gives its answer just before it releases the lock.
			testwait.Eventually(t, "the recovery to release the membership lock", s.k.membership.TryLock)
			s.k.membership.Unlock()
			checkStopped("after the recovery")
			if _, err := agentOf(s).Bootstrap(context.Background()); !errors.Is(err, knode.ErrForcedEtcd) {
				t.Errorf("a repeated bootstrap: %v, want %v", err, knode.ErrForcedEtcd)
			}
			checkStopped("after a repeated bootstrap")
			if err := s.k.replaceForcedEtcd(context.Background()); err == nil {
				t.Error("replaceForcedEtcd() succeeded although etcd was not stopped")
			}
			checkStopped("after another try")
			if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err == nil || refused(err, ReasonOwnMember) || !strings.Contains(err.Error(), "etcd still runs with --force-new-cluster") {
				t.Errorf("another request: %v, want a temporary error", err)
			}

			repaired.Store(true)
			if err := s.k.replaceForcedEtcd(context.Background()); err != nil {
				t.Fatal(err)
			}
			checkNormalPods(t, s, before)
			if busy := agentOf(s).Busy(); busy != "" {
				t.Errorf("busy %q afterwards", busy)
			}
		})
	}
}

// A request that comes while the agent stops starts no recovery, for which nothing would wait.
func TestEtcdRecoverAfterTheAgentStopped(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	before := manifestsOf(t, s)
	s.k.endLife()
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err == nil || refused(err, ReasonRecoveryFailed) || !strings.Contains(err.Error(), "the node's agent is stopping") {
		t.Errorf("%v, want a temporary error", err)
	}
	if calls := node.called(); len(calls) != 0 || s.k.recovering != nil {
		t.Errorf("a recovery started: %q", calls)
	}
	checkNormalPods(t, s, before)
}

// The kubelet's restart waits for a preparation, and that for the lock which the recovery holds. If it
// fails, the recovery writes the static pods again and releases the lock without a second try.
func TestEtcdRecoverKubeletDoesNotRestart(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	s.k.stopped = true
	before := manifestsOf(t, s)
	restarts := 0
	s.k.hooks.RestartKubelet = func(context.Context) error { restarts++; return context.DeadlineExceeded }
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); !refused(err, ReasonRecoveryFailed) || !strings.Contains(err.Error(), "restart the kubelet: context deadline exceeded") {
		t.Errorf("%v, want a failed recovery", err)
	}
	if calls := node.called(); restarts != 1 || len(calls) != 0 {
		t.Errorf("%d restarts of the kubelet and the calls %q, want one restart", restarts, calls)
	}
	checkNormalPods(t, s, before)
}

// etcd without the flag must not list a lost member again.
func TestEtcdRecoverLostMemberIsBack(t *testing.T) {
	t.Parallel()
	s, f, node := lastNode(t)
	stops := 0
	node.onStop = func(context.Context) error {
		if stops++; stops == 2 {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.members = append(f.members, etcd.Member{ID: 0x2b, Name: "cp2"})
		}
		return nil
	}
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); !refused(err, ReasonRecoveryFailed) {
		t.Errorf("%v although cp2 is still a member, want a failed recovery", err)
	}
}

// A recovery that starts while the agent stops must not remove the static pods, because nothing would
// write them again until the next agent runs.
func TestStopControlPlaneAfterTheAgentStopped(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	before := manifestsOf(t, s)
	cp, err := s.k.controlPlane()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.k.stopControlPlane(ctx, cp.cluster); !errors.Is(err, context.Canceled) {
		t.Errorf("stop with an ended context: %v", err)
	}
	if after := manifestsOf(t, s); !maps.Equal(before, after) || len(node.called()) != 0 {
		t.Errorf("static pods %v and calls %q after an ended context", slices.Sorted(maps.Keys(after)), node.called())
	}
}

// forcedNode returns a node whose etcd still runs with --force-new-cluster after an interrupted
// recovery, and its static pods from before.
func forcedNode(t *testing.T) (*testNode, *nodeRuntime, map[string]string) {
	t.Helper()
	s, f, node := lastNode(t)
	before := manifestsOf(t, s)
	if err := s.k.state.RemoveStaticPods(); err != nil {
		t.Fatal(err)
	}
	if err := s.k.state.RenderForcedEtcd(); err != nil {
		t.Fatal(err)
	}
	node.mu.Lock()
	node.forced = true
	node.mu.Unlock()
	if err := f.Restart(true); err != nil {
		t.Fatal(err)
	}
	return s, node, before
}

// While the agent replaces a forced etcd, deliveries wait and no renewal starts. If the stop fails, it
// writes no static pods, and the error makes the control plane's loop try again.
func TestReplaceForcedEtcdFails(t *testing.T) {
	t.Parallel()
	s, node, before := forcedNode(t)
	node.onStop = func(context.Context) error {
		if busy := agentOf(s).Busy(); !strings.Contains(busy, "starting etcd without --force-new-cluster") {
			t.Errorf("busy %q while the forced etcd is replaced", busy)
		}
		if due, _, err := s.k.controlPlaneDue(time.Now()); err != nil || due {
			t.Errorf("due %v, %v while the forced etcd is replaced", due, err)
		}
		return errors.New("containerd is off")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.k.runControlPlaneOnce(ctx, func(int) {}); err == nil || !strings.Contains(err.Error(), "containerd is off") {
		t.Errorf("runControlPlaneOnce() = %v, want the failed stop", err)
	}
	if pods := manifestsOf(t, s); len(pods) != 0 {
		t.Errorf("wrote %v although etcd was not stopped", slices.Sorted(maps.Keys(pods)))
	}
	if busy := agentOf(s).Busy(); !strings.Contains(busy, "starting etcd without --force-new-cluster") {
		t.Errorf("busy %q before the next try", busy)
	}
	node.mu.Lock()
	node.onStop = nil
	node.mu.Unlock()
	if err := s.k.replaceForcedEtcd(context.Background()); err != nil {
		t.Errorf("the next try: %v", err)
	}
	if busy := agentOf(s).Busy(); busy != "" {
		t.Errorf("busy %q afterwards", busy)
	}
	checkNormalPods(t, s, before)
}

// After a failed preparation the loop cannot replace the forced etcd. The delivery that repairs it must
// not wait then. Once it did, the loop goes on.
func TestReplaceForcedEtcdAfterAFailedPreparation(t *testing.T) {
	t.Parallel()
	s, _, before := forcedNode(t)
	prepared := readFile(t, s.k.state.PreparedMarker())
	if err := os.Remove(s.k.state.PreparedMarker()); err != nil {
		t.Fatal(err)
	}
	write(t, s.k.state.PrepareError(), "no address matches\n")
	if err := s.k.runControlPlaneOnce(context.Background(), func(int) {}); !errors.Is(err, knode.ErrNotPrepared) {
		t.Errorf("runControlPlaneOnce() = %v, want %v", err, knode.ErrNotPrepared)
	}
	if busy := agentOf(s).Busy(); busy != "" {
		t.Errorf("busy %q after a failed preparation", busy)
	}
	if err := s.k.state.RenderStaticPods(); !errors.Is(err, knode.ErrForcedEtcd) {
		t.Errorf("RenderStaticPods() = %v, want %v", err, knode.ErrForcedEtcd)
	}
	if err := os.Remove(s.k.state.PrepareError()); err != nil {
		t.Fatal(err)
	}
	write(t, s.k.state.PreparedMarker(), prepared)
	if busy := agentOf(s).Busy(); busy == "" {
		t.Error("not busy once the node is prepared again")
	}
	if err := s.k.replaceForcedEtcd(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkNormalPods(t, s, before)
}

// A node that leaves etcd stops a forced etcd too, and is not busy with it afterwards.
func TestLeaveStopsAForcedEtcd(t *testing.T) {
	t.Parallel()
	s, node, _ := forcedNode(t)
	cp, err := s.k.controlPlane()
	if err != nil {
		t.Fatal(err)
	}
	// etcd ended, and the kubelet does not start it again before the leave removes its pod.
	node.mu.Lock()
	node.paused = true
	node.mu.Unlock()
	if err := node.stopStaticPods(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.k.finishLeave(context.Background(), cp.cluster, cp.name); err != nil {
		t.Fatal(err)
	}
	if forced, err := s.k.state.ForcedEtcd(); err != nil || forced {
		t.Errorf("a forced etcd may still run: %v, %v", forced, err)
	}
	if busy := agentOf(s).Busy(); busy != "" {
		t.Errorf("busy %q after the leave", busy)
	}
}

// An agent that stops writes no static pods for an etcd that it did not stop.
func TestReplaceForcedEtcdInterrupted(t *testing.T) {
	t.Parallel()
	s, node, _ := forcedNode(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	node.onStop = func(context.Context) error { cancel(); return ctx.Err() }
	if err := s.k.replaceForcedEtcd(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("replaceForcedEtcd() = %v, want %v", err, context.Canceled)
	}
	if pods := manifestsOf(t, s); len(pods) != 0 {
		t.Errorf("wrote %v", slices.Sorted(maps.Keys(pods)))
	}
}

// The control plane's loop can start again during a recovery, whose own forced etcd it must leave
// alone.
func TestReplaceForcedEtcdDuringARecovery(t *testing.T) {
	t.Parallel()
	s, f, node := lastNode(t)
	f.onForce = func() { f.quorum = false }
	recovered := make(chan error, 1)
	go func() {
		_, err := recoverWithin(s, time.Minute, "cp2", "cp3")
		recovered <- err
	}()
	testwait.Eventually(t, "the forced etcd", node.forcedEtcdRuns)
	tried := closedAfterWriting(t, filepath.Join(s.k.state.RunDir, ".pki.lock"))
	replaced := make(chan error, 1)
	go func() { replaced <- s.k.replaceForcedEtcd(context.Background()) }()
	select {
	case err := <-tried:
		if err != nil {
			t.Error(err)
		}
	case err := <-replaced:
		t.Errorf("replaceForcedEtcd() = %v without waiting for the recovery", err)
		replaced <- err
	case <-time.After(time.Minute):
		t.Error("replaceForcedEtcd did not try to take the lock")
	}
	f.mu.Lock()
	f.quorum = true
	f.mu.Unlock()
	if err := <-recovered; err != nil {
		t.Error(err)
	}
	if err := <-replaced; err != nil {
		t.Error(err)
	}
	node.wantCalls(0, recoverCalls)
}

// A certificate check during a recovery finds the static pods missing. It must not issue new
// certificates after the recovery, because that restarts etcd again.
func TestRenewalDuringARecovery(t *testing.T) {
	t.Parallel()
	s, _, node := lastNode(t)
	noEtcd(s.k)
	before := manifestsOf(t, s)
	release := startRecovery(t, s, node)
	if due, _, err := s.k.controlPlaneDue(time.Now()); err != nil || due {
		t.Errorf("due %v, %v during the recovery", due, err)
	}
	// The renewal looks at the static pods and then tries to take the lock.
	tried := closedAfterWriting(t, filepath.Join(s.k.state.RunDir, ".pki.lock"))
	renewed := make(chan error, 1)
	go func() { renewed <- s.k.renewControlPlane(context.Background(), time.Now()) }()
	select {
	case err := <-tried:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-renewed:
		t.Fatalf("the renewal did not wait for the recovery: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the renewal did not try to take the lock")
	}
	release(nil)
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); err != nil {
		t.Fatal(err)
	}
	if err := <-renewed; err != nil {
		t.Errorf("the renewal after the recovery: %v", err)
	}
	checkNormalPods(t, s, before)
}

// If the forced etcd never answers, the recovery gives up after recoverForceTimeout and starts the
// control plane again without the flag.
func TestEtcdRecoverFallsBack(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		s := bootstrappedNode(t)
		k := s.k
		before := manifestsOf(t, s)
		k.o.LocalEtcd = etcdtest.UnusedURL(t)
		var calls []string
		record := func(call string) {
			calls = append(calls, fmt.Sprintf("%s with %v", call, slices.Sorted(maps.Keys(manifestsOf(t, s)))))
		}
		k.hooks.RestartKubelet = func(ctx context.Context) error {
			record("restart the kubelet")
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > kubeletRestartTimeout {
				t.Errorf("the kubelet's restart ends at %v, want within %v", deadline, kubeletRestartTimeout)
			}
			return nil
		}
		k.hooks.StopStaticPods = func(context.Context) error { record("stop the pods"); return nil }
		k.hooks.EtcdStopped = func(context.Context, k8s.Cluster) error { return nil }
		k.hooks.EndpointReady = func(context.Context, k8s.Cluster, kpki.Secrets) bool { return false }
		// The loops do not belong to this test.
		k.stopped = true
		cp, err := k.controlPlane()
		if err != nil {
			t.Fatal(err)
		}
		r := &etcdRecovery{lost: []string{"cp2"}, done: make(chan struct{})}
		start := time.Now()
		k.runRecovery(context.Background(), r, recoveryPlan{
			node: cp, clusterID: fakeClusterID, self: etcd.Member{ID: 0x1a, Name: "n1"},
			others: []etcd.Member{{ID: 0x2b, Name: "cp2", PeerURLs: []string{etcdtest.UnusedURL(t)}}},
		})
		if took := time.Since(start); took < recoverForceTimeout || took > recoverForceTimeout+time.Minute {
			t.Errorf("the recovery took %v, want about %v", took, recoverForceTimeout)
		}
		if r.running() || !refused(r.err, ReasonRecoveryFailed) || !strings.Contains(r.err.Error(), "etcd does not answer") {
			t.Errorf("the recovery ended with %v", r.err)
		}
		stop := []string{"restart the kubelet with []", "stop the pods with []"}
		if want := slices.Concat(stop, stop); !slices.Equal(calls, want) {
			t.Errorf("calls %q, want %q", calls, want)
		}
		checkNormalPods(t, s, before)
	})
}

// If a lost member answers once the control plane stopped, etcd is not forced, and the control plane
// starts again.
func TestEtcdRecoverMemberReturns(t *testing.T) {
	t.Parallel()
	s, f, node := lastNode(t)
	before := manifestsOf(t, s)
	peer, err := url.Parse(f.members[1].PeerURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	node.onStop = func(context.Context) error {
		listener, err := net.Listen("tcp", peer.Host)
		if err == nil {
			t.Cleanup(func() { listener.Close() })
		}
		return err
	}
	if _, err := recoverWithin(s, time.Minute, "cp2", "cp3"); !refused(err, ReasonMemberAnswers) || !strings.Contains(err.Error(), "the etcd member cp2 still answers at "+peer.Host) {
		t.Errorf("a recovery while cp2 returns: %v", err)
	}
	node.wantCalls(0, append(slices.Clone(stopCalls), "start etcd"))
	checkNormalPods(t, s, before)
	if len(f.members) != 3 {
		t.Errorf("members %v, want all three", f.members)
	}
}

// If the agent stops while only the forced etcd is on disk, the next agent stops that etcd, because the
// kubelet may not replace it, and writes all static pods without the flag. It does so too if that etcd
// does not run yet, because the kubelet may be about to start it. Until then a new request does not
// claim that nothing is left to do, deliveries wait and no renewal starts.
func TestEtcdRecoverInterrupted(t *testing.T) {
	t.Parallel()
	for name, etcdRuns := range map[string]bool{"before etcd runs": false, "while the forced etcd runs": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testEtcdRecoverInterrupted(t, etcdRuns)
		})
	}
}

func testEtcdRecoverInterrupted(t *testing.T, etcdRuns bool) {
	s, f, node := lastNode(t)
	before := manifestsOf(t, s)
	node.mu.Lock()
	node.paused = !etcdRuns
	node.mu.Unlock()
	// The forced etcd runs, but does not answer clients yet.
	f.onForce = func() { f.quorum = false }
	asked := make(chan error, 1)
	go func() {
		_, err := recoverWithin(s, time.Minute, "cp2", "cp3")
		asked <- err
	}()
	forced := func() bool {
		pods := manifestsOf(t, s)
		return len(pods) == 1 && strings.Contains(pods["etcd.json"], "--force-new-cluster")
	}
	testwait.Eventually(t, "the forced etcd", func() bool { return forced() && node.forcedEtcdRuns() == etcdRuns })
	s.Stop()
	if err := <-asked; err == nil {
		t.Error("the interrupted recovery succeeded")
	}
	if !forced() {
		t.Fatalf("static pods %v after the agent stopped, want the forced etcd alone", slices.Sorted(maps.Keys(manifestsOf(t, s))))
	}

	o := s.k.o
	o.Paths, o.Hooks, o.Timing = s.k.state.Paths, s.k.hooks, s.k.timing
	next := &testNode{k: newSide(o)}
	t.Cleanup(next.Stop)
	first := len(node.called())
	want := append(slices.Clone(stopCalls), "start etcd")
	f.mu.Lock()
	f.quorum, f.onForce = true, nil
	f.mu.Unlock()
	if _, err := recoverWithin(next, time.Minute, "cp2", "cp3"); err == nil || refused(err, ReasonOwnMember) || !strings.Contains(err.Error(), "etcd still runs with --force-new-cluster") {
		t.Errorf("a request before the forced etcd was stopped: %v, want a temporary error", err)
	}
	if busy := agentOf(next).Busy(); !strings.Contains(busy, "starting etcd without --force-new-cluster") {
		t.Errorf("the next agent is busy %q", busy)
	}
	if due, _, err := next.k.controlPlaneDue(time.Now()); err != nil || due {
		t.Errorf("a renewal is due for the next agent: %v, %v", due, err)
	}
	node.mu.Lock()
	node.paused = false
	node.mu.Unlock()
	next.k.startLoops()
	checkControlPlaneStarts(t, next)
	checkNormalPods(t, next, before)
	if etcdRuns {
		node.wantCalls(first, want)
	} else {
		testwait.Eventually(t, "the usual etcd", func() bool {
			node.mu.Lock()
			defer node.mu.Unlock()
			return node.running && !node.forced
		})
		if calls := node.called()[first:]; !slices.Contains(calls, "stop the pods") {
			t.Errorf("calls %q, want a stop of the control plane", calls)
		}
	}
}

// POST /etcd/recover passes the lost members to the recovery and returns its answer or refusal.
func TestEtcdRecoverEndpoint(t *testing.T) {
	t.Parallel()
	s, _, _ := lastNode(t)
	path := filepath.Join(t.TempDir(), "agent.sock")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- agentOf(s).Serve(ctx, path) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	testwait.Eventually(t, "the agent's socket", func() bool {
		_, err := AskBusy(ctx, path)
		return err == nil
	})
	var got RecoverAnswer
	if err := Ask(ctx, path, http.MethodPost, "/etcd/recover", RecoverRequest{Lost: []string{"cp2"}}, &got); !refused(err, ReasonLostMembers) {
		t.Errorf("an incomplete list: %v", err)
	}
	if err := Ask(ctx, path, http.MethodPost, "/etcd/recover", RecoverRequest{Lost: []string{"cp2", "cp3"}}, &got); err != nil || got.Member.Name != "n1" || len(got.Removed) != 2 {
		t.Errorf("the recovery: %+v, %v", got, err)
	}
}

// The API server at the cluster's endpoint is asked at the endpoint's addresses, so the check needs
// no DNS. It counts only if it is ready and has a certificate of the cluster's CA.
func TestEndpointReady(t *testing.T) {
	t.Parallel()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	other := etcdtest.NewCA(t)
	const host = "api.lab.invalid"
	serve := func(ca pki.CertKey, code int) k8s.Cluster {
		leaf, err := pki.IssueLeaf(ca, pki.Leaf{CommonName: "kube-apiserver", DNSNames: []string{host}, Server: true}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		cert, err := tls.X509KeyPair([]byte(leaf.Certificate), []byte(leaf.Key))
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/readyz" {
				w.WriteHeader(code)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		address := netip.MustParseAddrPort(srv.Listener.Addr().String())
		return k8s.Cluster{Endpoint: fmt.Sprintf("https://%s:%d", host, address.Port()), EndpointAddresses: []netip.Addr{address.Addr()}}
	}
	for name, tc := range map[string]struct {
		cluster k8s.Cluster
		want    bool
	}{
		"ready":             {serve(share.CA, http.StatusOK), true},
		"not ready":         {serve(share.CA, http.StatusInternalServerError), false},
		"another cluster's": {serve(other, http.StatusOK), false},
	} {
		if got := endpointReady(context.Background(), tc.cluster, share); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
