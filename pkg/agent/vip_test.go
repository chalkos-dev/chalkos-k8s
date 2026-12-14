package agent

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/vip"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// fakeAddresses stands for a node's VIPs; it counts how often they were released and how often
// they were held at once.
type fakeAddresses struct {
	held     atomic.Bool
	released atomic.Int32
	mu       sync.Mutex
	holders  int
	most     int
}

func (f *fakeAddresses) Acquire() error {
	if !f.held.Swap(true) {
		f.mu.Lock()
		f.holders++
		f.most = max(f.most, f.holders)
		f.mu.Unlock()
	}
	return nil
}

func (f *fakeAddresses) Release() error {
	if f.held.Swap(false) {
		f.mu.Lock()
		f.holders--
		f.mu.Unlock()
	}
	f.released.Add(1)
	return nil
}

func TestStatusVIP(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.BootstrappedMarker(), "")
	withVIP(t, k.state.Cluster)
	if st, err := k.status(context.Background()); err != nil || st.VIP != "standby" {
		t.Errorf("status %v, %v, want a standby", st, err)
	}
	k.vipHolder.Acquired()
	if st, err := k.status(context.Background()); err != nil || st.VIP != "holder" {
		t.Errorf("status %v, %v, want the holder", st, err)
	}
}

// A node whose removal of the VIPs failed may still have them: it counts as their holder, and
// vip-release says why it does not return.
func TestReleaseVIPWhileTheRemovalFails(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.BootstrappedMarker(), "")
	withVIP(t, k.state.Cluster)
	k.vipHolder.Acquired()
	k.vipHolder.Released(errors.New("remove 10.0.0.10 on eth0: device busy"))
	if st, err := k.status(context.Background()); err != nil || st.VIP != "holder" {
		t.Errorf("status %v, %v, want the holder", st, err)
	}
	// vip-release answers within its own bound, before the hook's request ends, so the hook gets
	// the reason rather than a cancelled request.
	testwait.Bubble(t, func(t *testing.T) {
		started := time.Now()
		_, err := (&Agent{k: k}).ReleaseVIP(context.Background())
		if err == nil || !strings.Contains(err.Error(), "may still hold the VIPs: remove 10.0.0.10 on eth0: device busy") {
			t.Errorf("vip-release: %v, want why the node may still hold the VIPs", err)
		}
		if took := time.Since(started); took != VIPReleaseTimeout {
			t.Errorf("vip-release answered after %v, want %v", took, VIPReleaseTimeout)
		}
	})
}

// A removal that fails for a while and then succeeds releases the VIPs within vip-release's bound.
func TestReleaseVIPAfterTheRemovalFailedForAWhile(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	k.vipHolder.Acquired()
	k.vipHolder.Released(errors.New("remove 10.0.0.10 on eth0: device busy"))
	testwait.Bubble(t, func(t *testing.T) {
		type result struct {
			rel rollout.VIPReleased
			err error
		}
		done := make(chan result, 1)
		go func() {
			rel, err := (&Agent{k: k}).ReleaseVIP(context.Background())
			done <- result{rel, err}
		}()
		synctest.Wait() // vip-release waits for the removal
		k.vipHolder.Released(nil)
		if r := <-done; r.err != nil || !r.rel.Released {
			t.Errorf("vip-release %+v, %v, want the VIPs released", r.rel, r.err)
		}
	})
}

// TestStatusVIPOfAnotherProcess checks that an agent with NoVIP, whose VIP election runs in
// chalkos-k8s vip, tells the holder by the VIPs on the node's interfaces.
func TestStatusVIPOfAnotherProcess(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.BootstrappedMarker(), "")
	withVIP(t, k.state.Cluster)
	k.o.NoVIP = true
	var held bool
	var asked []netip.Addr
	k.hooks.HoldsVIP = func(c k8s.Cluster) (bool, error) {
		asked = c.VIPAddresses()
		return held, nil
	}
	if st, err := k.status(context.Background()); err != nil || st.VIP != "standby" {
		t.Errorf("status %v, %v, want a standby", st, err)
	}
	held = true
	if st, err := k.status(context.Background()); err != nil || st.VIP != "holder" {
		t.Errorf("status %v, %v, want the holder", st, err)
	}
	if want := []netip.Addr{netip.MustParseAddr("192.168.100.11")}; !slices.Equal(asked, want) {
		t.Errorf("HoldsVIP asked for %v, want %v", asked, want)
	}
}

// TestStatusVIPOfAnotherProcessUnknown checks that a node with NoVIP that cannot tell whether its
// interfaces have the VIPs says so, and counts as their holder in its facts, so vip-release runs
// before its reboot.
func TestStatusVIPOfAnotherProcessUnknown(t *testing.T) {
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.BootstrappedMarker(), "")
	withVIP(t, k.state.Cluster)
	k.o.NoVIP = true
	k.hooks.HoldsVIP = func(k8s.Cluster) (bool, error) {
		return false, errors.New("the address dump was interrupted 3 times")
	}
	if st, err := k.status(context.Background()); err != nil || st.VIP != "unknown: the address dump was interrupted 3 times" {
		t.Errorf("status %v, %v, want the VIPs unknown", st, err)
	}
	// No etcd member answers: a cancelled ask leaves the facts' etcd part empty at once.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if f, err := (&Agent{k: k}).Facts(ctx); err != nil || !f.VIP.Holder {
		t.Errorf("facts %+v, %v, want the node to count as the VIPs' holder", f, err)
	}
}

// withVIP gives the cluster of the cluster file at path the VIP 192.168.100.11, announced on L2.
func withVIP(t *testing.T, path string) {
	t.Helper()
	c, err := k8s.ReadCluster(path)
	if err != nil {
		t.Fatal(err)
	}
	c.VIP = k8s.VIP{Addresses: []netip.Addr{netip.MustParseAddr("192.168.100.11")}, Mode: "l2"}
	write(t, path, kubetest.JSON(t, c))
}

// vipControlPlane runs the VIP election of the bootstrapped control plane n1 on its own etcd
// member, with addrs standing for its VIPs and an API server that is always ready.
func vipControlPlane(t *testing.T) (*side, *fakeAddresses) {
	t.Helper()
	s, _, _ := memberNode(t)
	k := s.k
	withVIP(t, k.state.Cluster)
	addrs := &fakeAddresses{}
	k.hooks.VIPAddresses = func(k8s.Cluster, knode.State) (vip.Holder, error) { return addrs, nil }
	k.hooks.APIServerReady = func(context.Context, k8s.Cluster, kpki.Secrets) bool { return true }
	// A lease of seconds keeps a busy machine's delays within its renewals.
	k.timing.VIPTTL, k.timing.VIPInterval = 6, 50*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.superviseVIP(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return k, addrs
}

// changeShare writes the node's materials as change leaves them.
func changeShare(t *testing.T, p knode.State, change func(*kpki.Secrets)) {
	t.Helper()
	share, err := p.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	change(&share)
	kubernetestest.WriteMaterials(t, p.Paths, kubernetestest.MaterialsOf(share))
}

// A share that changes the etcd CAs the node trusts restarts the VIP election, which dialled etcd
// with the share it started with: the holder releases the VIPs, and takes them again on a
// connection of the new share.
func TestVIPRestartsWhenEtcdTrustChanges(t *testing.T) {
	k, addrs := vipControlPlane(t)
	held := func() bool { return addrs.held.Load() && k.vipHolder.Holds() }
	testwait.Eventually(t, "the node holds the VIPs", held)
	released := addrs.released.Load()

	etcdCA, err := pki.NewCA("new etcd CA", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	changeShare(t, k.state, func(s *kpki.Secrets) {
		s.Accepted = &k8ssecrets.KubernetesAccepted{EtcdCA: []string{etcdCA.Certificate}}
	})
	testwait.Eventually(t, "the VIPs released and held again", func() bool { return addrs.released.Load() > released && held() })
	addrs.mu.Lock()
	most := addrs.most
	addrs.mu.Unlock()
	if most != 1 {
		t.Errorf("the VIPs were held %d times at once", most)
	}
}

// The etcd trust, on whose change the VIP election starts again, changes with the etcd CAs the
// share accepts and the one that issues the node's credential, and with nothing else.
func TestEtcdTrust(t *testing.T) {
	share := kubernetestest.Secrets(t, k8s.KindControlPlane, "n1")
	ca, err := pki.NewCA("new CA", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		change  func(s *kpki.Secrets)
		changes bool
	}{
		"accepted Kubernetes CA": {func(s *kpki.Secrets) { s.Accepted = &k8ssecrets.KubernetesAccepted{CA: []string{ca.Certificate}} }, false},
		"accepted etcd CA": {func(s *kpki.Secrets) {
			s.Accepted = &k8ssecrets.KubernetesAccepted{EtcdCA: []string{ca.Certificate}}
		}, true},
		"issuing etcd CA": {func(s *kpki.Secrets) { s.EtcdCA = &ca }, true},
	} {
		changed := share
		tc.change(&changed)
		if got := etcdTrust(changed) != etcdTrust(share); got != tc.changes {
			t.Errorf("%s: the etcd trust changes: %v, want %v", name, got, tc.changes)
		}
	}
}
