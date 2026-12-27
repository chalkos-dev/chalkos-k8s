package agent

import (
	"cmp"
	"context"
	"log"
	"net/netip"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/vip"
	"github.com/chalkos-dev/chalkos/pkg/chalkd/renewal"
	"github.com/chalkos-dev/chalkos/pkg/config"
)

// side is the node's Kubernetes side: its loops and their state.
type side struct {
	state  knode.State
	hooks  Hooks
	timing Timing
	// o holds the string options given to New, with chalkd's own values for empty ones. Its Paths,
	// Hooks and Timing are zero; they are in state, hooks and timing.
	o Options

	// membership serialises the bootstrap and the join, because both make the node an etcd member.
	membership sync.Mutex

	// vipHolder tells whether the node holds the VIPs. vipStandDown keeps the node out of the VIP
	// election after vip-release, until vip-resume.
	vipHolder    vip.Ownership
	vipStandDown vip.StandDown

	mu sync.Mutex
	// group runs the loops until stopLoops ends them. It is nil while none runs.
	group *loopGroup
	// joining is set while the join's loop runs. joinStep is what it is doing or why it last
	// failed. joinWaiting is set while it finds no cluster.
	joining     bool
	joinStep    string
	joinWaiting bool
	started     bool
	// stopped is set once chalkd stops. No loop starts after that.
	stopped bool
	// renewal is the etcd restart that the last renewal of the control plane's certificates
	// reserved. It is set once the renewal wrote the certificates and zero again once
	// releaseRenewal released it.
	renewal renewalRestart
	// recovering is the last recovery of etcd since the agent started. It is nil if there was none.
	recovering *etcdRecovery
	// replacing is set while replaceForcedEtcd stops the control plane.
	replacing bool
	// split describes how the node's etcd and the other control planes' belong to different
	// clusters. It is empty when they do not.
	split string
	// reload asks the running loop to start again.
	reload chan struct{}
	// done is closed once the manifests were applied. count is how many there were.
	done  chan struct{}
	count int
	// leaves renews the control plane's certificates while the control plane's loop runs.
	leaves *renewal.Renewal

	// life ends when chalkd stops, and endLife ends it. background are the goroutines that run until
	// then or until they are done, such as a recovery of etcd.
	life       context.Context
	endLife    context.CancelFunc
	background sync.WaitGroup

	// apiMu guards api, chalkd's client for the API server; see ownAPIClient.
	apiMu sync.Mutex
	api   *apiConn
}

// Hooks are the functions through which the Kubernetes side reaches the cluster, the node and the
// unit's credentials. New replaces each nil one with the agent's own. Tests set their own.
type Hooks struct {
	// Addons returns the node's Addon documents, which the control plane applies after chalkos's
	// add-ons. The kind is withheld, so the unit gets the documents through its credentials.
	Addons func() ([]config.Document, error)
	// Objects returns the objects the control plane applies for the cluster: chalkos's add-ons,
	// followed by the objects of the Addon documents.
	Objects func(c k8s.Cluster) ([]map[string]any, error)
	// ControlPlane runs on a bootstrapped control-plane node until ctx ends or it fails. It applies
	// the manifests and then calls applied with their number. It also approves kubelet serving
	// certificates.
	ControlPlane func(ctx context.Context, share kpki.Secrets, applied func(n int)) error
	// Node returns the node's Node object.
	Node func(ctx context.Context) (*corev1.Node, error)
	// Pods returns the pods bound to the node, read with the kubelet's credentials.
	Pods func(ctx context.Context, node string) ([]corev1.Pod, error)
	// EtcdEndpoints returns the client URLs of the cluster's other etcd members, as listed by the
	// API server at the cluster's endpoint. It fails while there is none.
	EtcdEndpoints func(ctx context.Context, c k8s.Cluster, share kpki.Secrets, self []netip.Addr) ([]string, error)
	// ClusterAnswers reports whether an API server with the materials' CA answers at the cluster's
	// endpoint. It fails when it cannot tell.
	ClusterAnswers func(ctx context.Context, c k8s.Cluster, share kpki.Secrets) (bool, error)
	// VIPAddresses are the cluster's VIPs on this node's interfaces.
	VIPAddresses func(c k8s.Cluster, s knode.State) (vip.Holder, error)
	// HoldsVIP reports whether the cluster's VIPs are on the node's interfaces. With NoVIP, this is
	// how the agent learns whether chalkos-k8s vip holds them.
	HoldsVIP func(c k8s.Cluster) (bool, error)
	// APIServerReady reports whether the node's API server is ready.
	APIServerReady func(ctx context.Context, c k8s.Cluster, share kpki.Secrets) bool
	// EndpointReady reports whether an API server at the cluster's endpoint is ready.
	EndpointReady func(ctx context.Context, c k8s.Cluster, share kpki.Secrets) bool
	// StopStaticPods stops the control plane's pods through the container runtime. Their manifests
	// are gone, and the kubelet was restarted since.
	StopStaticPods func(ctx context.Context) error
	// ForcedEtcdRuns reports whether an etcd with --force-new-cluster runs.
	ForcedEtcdRuns func(ctx context.Context) (bool, error)
	// EtcdStopped waits until the node's etcd has stopped after its static pod was removed.
	EtcdStopped func(ctx context.Context, c k8s.Cluster) error
	// EtcdLogf logs side effects of chalkd's etcd clients, such as a leadership they handed off or
	// failed to hand off.
	EtcdLogf func(format string, args ...any)
	// CheckControlPlane checks that the node's API server and etcd run with the node's current
	// certificates. The error says what does not.
	CheckControlPlane func(ctx context.Context, c k8s.Cluster, share kpki.Secrets) error
	// APIClient returns a client for the node's own API server.
	APIClient func(c k8s.Cluster, share kpki.Secrets) (kubernetes.Interface, error)
	// Approve approves kubelet serving certificates of cluster c through the API server at cfg
	// until ctx ends.
	Approve func(ctx context.Context, c k8s.Cluster, cfg *rest.Config)
	// RestartKubelet restarts the node's kubelet.
	RestartKubelet func(ctx context.Context) error
	// RouteSource returns the source address the node uses to connect to dst.
	RouteSource func(dst netip.Addr) (netip.Addr, error)
}

// Timing holds the waits and timeouts of the Kubernetes side. A zero field takes its default
// (withDefaults).
type Timing struct {
	// JoinRetry is the wait between two attempts to join the cluster.
	JoinRetry time.Duration
	// PromoteTimeout is how long the join waits for its learner to catch up with the leader
	// before it starts over.
	PromoteTimeout time.Duration
	// VIPTTL is the lifetime in seconds of the lease on the VIPs. VIPInterval is the time between
	// two health checks of the API server.
	VIPTTL      int
	VIPInterval time.Duration
	// EtcdTimeout bounds each request to etcd, so a member that does not answer cannot block a loop
	// or the membership lock.
	EtcdTimeout time.Duration
	// EtcdStatusTimeout is how long a health check waits for each etcd member. Zero means the etcd
	// client's default of three seconds. Tests raise it, because their members share one busy
	// process.
	EtcdStatusTimeout time.Duration
	// EtcdRetry is the wait before asking again to remove an etcd member after a temporary refusal,
	// as right after another member joined.
	EtcdRetry time.Duration
	// Poll is how often a rotation step, a drain, a join or a recovery of etcd checks what it is
	// waiting for.
	Poll time.Duration
	// RecoverWait is how long a request waits for a recovery of etcd before it returns the current
	// step.
	RecoverWait time.Duration
}

// DefaultEtcdTimeout is the default of Timing.EtcdTimeout.
const DefaultEtcdTimeout = 30 * time.Second

// DefaultRecoverWait is the default of Timing.RecoverWait.
const DefaultRecoverWait = time.Minute

// withDefaults returns t with its zero fields set to their defaults, except EtcdStatusTimeout.
func (t Timing) withDefaults() Timing {
	t.JoinRetry = cmp.Or(t.JoinRetry, 10*time.Second)
	t.PromoteTimeout = cmp.Or(t.PromoteTimeout, 10*time.Minute)
	t.VIPTTL = cmp.Or(t.VIPTTL, vip.DefaultTTL)
	t.VIPInterval = cmp.Or(t.VIPInterval, vip.DefaultInterval)
	t.EtcdTimeout = cmp.Or(t.EtcdTimeout, DefaultEtcdTimeout)
	t.EtcdRetry = cmp.Or(t.EtcdRetry, time.Second)
	t.Poll = cmp.Or(t.Poll, 2*time.Second)
	t.RecoverWait = cmp.Or(t.RecoverWait, DefaultRecoverWait)
	return t
}

// Options configure the Kubernetes flavor that New returns. Zero fields use chalkd's defaults: the
// node's paths, chalkd's hooks and the default timing.
type Options struct {
	Paths  knode.Paths
	Hooks  Hooks
	Timing Timing
	// LocalEtcd is where chalkd reaches the node's own etcd member; empty means the cluster's
	// LocalEtcd.
	LocalEtcd string
	// LocalEtcdPeer is the peer URL of the node's own etcd member; empty means the one at the node's
	// pinned address.
	LocalEtcdPeer string
	// ContainerdSocket is the socket at which containerd serves the CRI. Empty means
	// containerdSocket. Tests replace it.
	ContainerdSocket string
	// Kubelet is the kubelet's health endpoint; empty means http://127.0.0.1:10248/healthz.
	Kubelet string
	// ImageFile is the running image's image.json. Empty means k8s.ImageFile. Tests replace it.
	ImageFile string
	// ClusterFile is where the cluster from the config is written. Empty means k8s.ClusterFile.
	// Tests replace it.
	ClusterFile string
	// BootIDFile has the ID of the running boot. Empty means bootIDFile. Tests replace it.
	BootIDFile string
	// TasksDir is where containerd keeps its running containers. Empty means tasksDir. Tests replace
	// it.
	TasksDir string
	// NoVIP leaves the VIP election to the separate process chalkos-k8s vip.
	NoVIP bool
	// VIPSocket is the socket of chalkos-k8s vip. With NoVIP, the agent asks it to release the VIPs
	// before the node leaves etcd. Empty means VIPSocket. Tests replace it.
	VIPSocket string
}

// leavesProblem returns why the last renewal of the control plane's certificates failed, or "" if
// it did not.
func (k *side) leavesProblem() string {
	k.mu.Lock()
	leaves := k.leaves
	k.mu.Unlock()
	if leaves == nil {
		return ""
	}
	return leaves.Problem()
}

// newSide returns the Kubernetes side of a node.
func newSide(o Options) *side {
	o.Kubelet = cmp.Or(o.Kubelet, "http://127.0.0.1:10248/healthz")
	o.ImageFile = cmp.Or(o.ImageFile, k8s.ImageFile)
	o.ClusterFile = cmp.Or(o.ClusterFile, k8s.ClusterFile)
	o.BootIDFile = cmp.Or(o.BootIDFile, bootIDFile)
	o.TasksDir = cmp.Or(o.TasksDir, tasksDir)
	o.VIPSocket = cmp.Or(o.VIPSocket, VIPSocket)
	o.ContainerdSocket = cmp.Or(o.ContainerdSocket, containerdSocket)
	k := &side{state: knode.State{Paths: o.Paths}, hooks: o.Hooks, timing: o.Timing.withDefaults(), o: o}
	k.life, k.endLife = context.WithCancel(context.Background())
	k.o.Paths, k.o.Hooks, k.o.Timing = knode.Paths{}, Hooks{}, Timing{}
	if k.state.Paths == (knode.Paths{}) {
		k.state.Paths = knode.DefaultPaths()
	}
	h := &k.hooks
	if h.Addons == nil {
		h.Addons = func() ([]config.Document, error) { return GrantedDocuments(k.state.Credentials, "Addon") }
	}
	if h.Objects == nil {
		h.Objects = k.objects
	}
	if h.ControlPlane == nil {
		h.ControlPlane = k.runControlPlane
	}
	if h.Node == nil {
		h.Node = k.node
	}
	if h.Pods == nil {
		h.Pods = k.pods
	}
	if h.EtcdEndpoints == nil {
		h.EtcdEndpoints = k.etcdEndpoints
	}
	if h.ClusterAnswers == nil {
		h.ClusterAnswers = clusterAnswers
	}
	if h.VIPAddresses == nil {
		h.VIPAddresses = vip.NodeAddresses
	}
	if h.HoldsVIP == nil {
		h.HoldsVIP = func(c k8s.Cluster) (bool, error) { return vip.Held(c.VIPAddresses()) }
	}
	if h.APIServerReady == nil {
		h.APIServerReady = apiServerReady
	}
	if h.EndpointReady == nil {
		h.EndpointReady = endpointReady
	}
	if h.StopStaticPods == nil {
		h.StopStaticPods = k.stopStaticPods
	}
	if h.ForcedEtcdRuns == nil {
		h.ForcedEtcdRuns = k.forcedEtcdRuns
	}
	if h.EtcdStopped == nil {
		h.EtcdStopped = etcdStopped
	}
	if h.EtcdLogf == nil {
		h.EtcdLogf = func(format string, args ...any) { log.Printf("kubernetes: "+format, args...) }
	}
	if h.CheckControlPlane == nil {
		h.CheckControlPlane = k.checkControlPlane
	}
	if h.APIClient == nil {
		h.APIClient = k.ownAPIClient
	}
	if h.RestartKubelet == nil {
		h.RestartKubelet = restartKubelet
	}
	if h.Approve == nil {
		h.Approve = k.approveServing
	}
	if h.RouteSource == nil {
		h.RouteSource = nodeip.RouteSource
	}
	return k
}

// loops returns the group the loops run in. The caller holds k.mu.
func (k *side) loops() *loopGroup {
	if k.group == nil {
		k.group = newLoopGroup()
	}
	return k.group
}

// stop ends the loops for good because chalkd stops. Later calls of startLoops or
// reloadControlPlane start nothing.
func (k *side) stop() {
	k.mu.Lock()
	k.stopped = true
	k.mu.Unlock()
	k.endLife()
	k.stopLoops(context.Background())
	k.background.Wait()
}

// stopTimeout bounds how long stopLoops waits for all loops together.
const stopTimeout = 15 * time.Second

// stopLoops ends the loops and waits for them, up to stopTimeout or until ctx ends. startLoops
// starts them again. It waits for three things:
// - the agent's own VIP election released the VIPs, which must never stay on a node that no longer
// renews their lease
// - the join stopped
// - a running renewal of the control plane's certificates, which renders the static pods, ended
//
// With NoVIP, chalkos-k8s vip runs the election instead, and releaseVIP asks it for the VIPs.
func (k *side) stopLoops(ctx context.Context) {
	k.mu.Lock()
	g := k.group
	k.group = nil
	k.started, k.joining = false, false
	// A bootstrap waits on done until the manifests were applied. An open channel is therefore kept
	// for the next start, whose loop closes it. A closed one is replaced.
	select {
	case <-k.done:
		k.done = nil
	default:
	}
	k.mu.Unlock()
	if g != nil {
		g.Stop(ctx, stopTimeout)
	}
}

// startLoops runs the control plane's loop on a bootstrapped control plane, and the join on one
// that is neither bootstrapped nor left etcd. A loop that already runs is not started again.
func (k *side) startLoops() {
	c, err := k.cluster()
	if err != nil {
		log.Printf("kubernetes: %v", err)
		return
	}
	m, leftovers, err := k.state.ReadMembership()
	if err != nil {
		log.Printf("kubernetes: %v", err)
		return
	}
	if c.Kind != k8s.KindControlPlane {
		return
	}
	switch m {
	case knode.MembershipLeft:
		// A node that left etcd can only join again after a reinstall.
	case knode.MembershipBootstrapped:
		if leftovers.EtcdDataMissing {
			log.Printf("kubernetes: %v", knode.ErrEtcdDataMissing)
			return
		}
		k.start()
	default:
		k.startJoin()
	}
}

// start runs the control plane's loop and, if the cluster has VIPs, the VIP election, unless they
// already run. It returns the channel that is closed once the manifests were applied.
func (k *side) start() chan struct{} {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.startLocked()
}

// startLocked is start for callers that hold k.mu.
func (k *side) startLocked() chan struct{} {
	if k.done == nil {
		k.done = make(chan struct{})
	}
	if k.started || k.stopped {
		return k.done
	}
	k.started = true
	k.reload = make(chan struct{}, 1)
	done := k.done
	g := k.loops()
	if c, err := k.cluster(); err != nil {
		log.Printf("kubernetes: %v", err)
	} else if len(c.VIP.Addresses) > 0 && !k.o.NoVIP {
		g.Go("the VIP election", k.superviseVIP)
	}
	if k.leaves == nil {
		k.leaves = k.controlPlaneRenewal()
	}
	g.Go("the certificate renewal", k.leaves.Run)
	reload := k.reload
	g.Go("the control plane's loop", func(ctx context.Context) {
		k.superviseControlPlane(ctx, func(n int) {
			// done survives a restart, so a loop that was stopped may still report. Only the first
			// report closes the channel.
			k.mu.Lock()
			defer k.mu.Unlock()
			select {
			case <-done:
			default:
				k.count = n
				close(done)
			}
		}, reload)
	})
	return done
}

// appliedLocked reports whether the control plane's loop has applied the manifests since it
// started. The caller holds k.mu.
func (k *side) appliedLocked() bool {
	if k.done == nil {
		return false
	}
	select {
	case <-k.done:
		return true
	default:
		return false
	}
}

// restart restarts the loops, for example after the cluster's settings changed. The VIP election,
// the join and the control plane's loop read the settings only when they start. ctx bounds the wait
// for the loops to stop.
func (k *side) restart(ctx context.Context) {
	k.stopLoops(ctx)
	k.startLoops()
}

// reloadControlPlane restarts a running control plane's loop, which then reads the materials and
// the cluster again and applies the control plane's objects again. If no loop runs, it starts one
// on a bootstrapped control plane.
func (k *side) reloadControlPlane() {
	k.mu.Lock()
	started, reload := k.started, k.reload
	k.mu.Unlock()
	if !started {
		k.startLoops()
		return
	}
	select {
	case reload <- struct{}{}:
	default:
		// A reload is already pending and will read the current materials.
	}
}

// etcdRequest bounds one request to etcd, including its health checks.
func (k *side) etcdRequest(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, k.timing.EtcdTimeout)
}

// localEtcd returns where chalkd reaches the node's own etcd member.
func (k *side) localEtcd(c k8s.Cluster) string {
	return cmp.Or(k.o.LocalEtcd, c.LocalEtcd())
}
