// Package etcdtest runs etcd members inside a test. They use mutual TLS from a test CA, as on a
// control-plane node.
package etcdtest

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.etcd.io/etcd/client/pkg/v3/transport"
	"go.etcd.io/etcd/server/v3/embed"
	"go.etcd.io/etcd/server/v3/storage/wal"
	"go.uber.org/zap"
	"golang.org/x/sys/unix"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// NewCA returns a CA for the members and their clients.
func NewCA(t testing.TB) pki.CertKey {
	t.Helper()
	ca, err := pki.NewCA("etcd-ca", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// ClientTLS returns the TLS configuration of a client with a certificate from ca.
func ClientTLS(t testing.TB, ca pki.CertKey) *tls.Config {
	t.Helper()
	ck, err := pki.IssueLeaf(ca, pki.Leaf{CommonName: "client", Client: true}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair([]byte(ck.Certificate), []byte(ck.Key))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca.Certificate))
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: roots, MinVersion: tls.VersionTLS12}
}

// PeerURL returns a peer URL on a free port, for adding a member before it starts. The port stays
// reserved until a member starts on it or the test ends, so no other test can take it.
func PeerURL(t testing.TB) string {
	t.Helper()
	return "https://" + reserve(t)
}

// UnusedURL returns a URL at which nothing listens, like that of a member whose machine is off.
// Connections to it are refused. No other test gets its port until this one ends, but the test can
// listen on it itself.
func UnusedURL(t testing.TB) string {
	t.Helper()
	u := PeerURL(t)
	if err := freeForTest(t, u); err != nil {
		t.Fatal(err)
	}
	return u
}

// Member is an etcd member that StartNew, StartAdvertising or StartExisting started.
type Member struct {
	Name      string
	ClientURL string
	PeerURL   string
	// config returns the configuration that the member starts with.
	config func() *embed.Config

	// mu guards etcd, which is nil while the member is stopped.
	mu   sync.Mutex
	etcd *embed.Etcd
}

// StartNew starts the only member of a new cluster.
func StartNew(t testing.TB, ca pki.CertKey, name string) *Member {
	t.Helper()
	return start(t, ca, name, "", "", "", embed.ClusterStateFlagNew)
}

// StartAdvertising starts the only member of a new cluster. It advertises peerURL, such as a node's
// address, to its peers but listens on a free local port.
func StartAdvertising(t testing.TB, ca pki.CertKey, name, peerURL string) *Member {
	t.Helper()
	return start(t, ca, name, "", peerURL, "", embed.ClusterStateFlagNew)
}

// StartExisting starts a member that was already added to a cluster at peerURL, with the initial
// cluster and etcd's --initial-cluster-state=existing.
func StartExisting(t testing.TB, ca pki.CertKey, name, peerURL, initialCluster string) *Member {
	t.Helper()
	knownToPeers(t, ca, peerURL, initialCluster)
	return start(t, ca, name, peerURL, peerURL, initialCluster, embed.ClusterStateFlagExisting)
}

// peerMember is a member as listed by a peer listener at /members.
type peerMember struct {
	PeerURLs []string `json:"peerURLs"`
}

// knownToPeers waits until at least one other member of initialCluster answers and all that answer
// list the member at peerURL.
//
// The leader adds a member before the followers apply the addition. A starting member reads the
// cluster from the first peer that answers. If that is a follower that lags behind, the cluster has
// one member fewer than initialCluster, and etcd refuses to start ("member count is unequal").
func knownToPeers(t testing.TB, ca pki.CertKey, peerURL, initialCluster string) {
	t.Helper()
	transport := &http.Transport{TLSClientConfig: ClientTLS(t, ca)}
	defer transport.CloseIdleConnections()
	hc := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	// lists reports whether the member at peer answers, and whether it lists the new member.
	lists := func(peer string) (answers, listed bool) {
		resp, err := hc.Get(peer + "/members")
		if err != nil {
			return false, false
		}
		defer resp.Body.Close()
		var members []peerMember
		if err := json.NewDecoder(resp.Body).Decode(&members); err != nil {
			return false, false
		}
		return true, slices.ContainsFunc(members, func(m peerMember) bool { return slices.Contains(m.PeerURLs, peerURL) })
	}
	testwait.Eventually(t, "the members to list the member at "+peerURL, func() bool {
		answered := false
		for entry := range strings.SplitSeq(initialCluster, ",") {
			_, peer, _ := strings.Cut(entry, "=")
			if peer == peerURL {
				continue
			}
			answers, listed := lists(peer)
			if answers && !listed {
				return false
			}
			answered = answered || answers
		}
		return answered
	})
}

// startAttempts is how often start tries to start a member when etcd finds a port taken. Between
// the release of the port and etcd listening on it, a connection of another test may take it. Each
// attempt uses new free ports, except for a peer URL given by the caller.
const startAttempts = 5

// start starts the member with the name and waits until it is ready. An empty listenPeerURL means a
// free port. An empty peerURL advertises the URL it listens on. An empty initialCluster means only
// this member.
func start(t testing.TB, ca pki.CertKey, name, listenPeerURL, peerURL, initialCluster, state string) *Member {
	t.Helper()
	var m *Member
	for attempt := 1; ; attempt++ {
		listen := listenPeerURL
		if listen == "" {
			listen = PeerURL(t)
		}
		advertise := cmp.Or(peerURL, listen)
		clientURL := "https://" + reserve(t)
		var err error
		m, err = startEtcd(t, ca, name, listen, advertise, clientURL, cmp.Or(initialCluster, name+"="+advertise), state)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EADDRINUSE) || attempt == startAttempts {
			t.Fatalf("start etcd member %s: %v", name, err)
		}
	}
	t.Cleanup(m.Stop)
	e := m.etcd
	select {
	case <-e.Server.ReadyNotify():
	case err := <-e.Err():
		t.Fatalf("etcd member %s: %v", name, err)
	case <-time.After(time.Minute):
		t.Fatalf("etcd member %s did not become ready", name)
	}
	// A joining member refuses a cluster whose version is not decided yet. On a busy machine, a
	// member may be ready before that.
	testwait.Eventually(t, "the cluster version of etcd member "+name, func() bool { return e.Server.ClusterVersion() != nil })
	return m
}

// startEtcd releases the ports of the URLs and starts etcd on them. It does not wait until etcd is
// ready.
func startEtcd(t testing.TB, ca pki.CertKey, name, listenPeerURL, peerURL, clientURL, initialCluster, state string) (*Member, error) {
	t.Helper()
	dir := memDir(t)
	peer := parse(t, peerURL)
	tlsInfo := serverTLS(t, ca, name, net.ParseIP(peer.Hostname()), dir)
	listenClient, listenPeer := parse(t, clientURL), parse(t, listenPeerURL)
	// embed.StartEtcd changes the configuration it is given, so each start gets a new one.
	config := func() *embed.Config {
		cfg := embed.NewConfig()
		cfg.Name = name
		cfg.Dir = filepath.Join(dir, "data")
		cfg.ListenClientUrls = []url.URL{listenClient}
		cfg.AdvertiseClientUrls = cfg.ListenClientUrls
		cfg.ListenPeerUrls = []url.URL{listenPeer}
		cfg.AdvertisePeerUrls = []url.URL{peer}
		cfg.InitialCluster = initialCluster
		cfg.ClusterState = state
		cfg.ClientTLSInfo = tlsInfo
		cfg.PeerTLSInfo = tlsInfo
		cfg.ZapLoggerBuilder = embed.NewZapLoggerBuilder(zap.NewNop())
		// Short ticks speed up elections and the leader hand-over on stop.
		cfg.TickMs, cfg.ElectionMs = 10, 100
		// The data is thrown away after the test. Syncing it would stall the members whenever the disk
		// is busy, and delay elections and member changes.
		cfg.UnsafeNoFsync = true
		return cfg
	}
	for _, u := range []string{listenPeerURL, clientURL} {
		// If another connection takes the port here, etcd could not listen on it either.
		if err := freeForTest(t, u); err != nil {
			return nil, err
		}
	}
	e, err := embed.StartEtcd(config())
	if err != nil {
		return nil, err
	}
	return &Member{Name: name, ClientURL: clientURL, PeerURL: peerURL, config: config, etcd: e}, nil
}

func init() {
	// A member preallocates two WAL segments, by default 64 MB each, and memDir puts them in
	// memory. The tests write only a fraction of a segment.
	wal.SegmentSizeBytes = 1 << 20
}

// memDir returns a directory for a member's data. It is in memory if the system has such a file
// system, and an ordinary temporary directory otherwise. Even unsynced writes go through the page
// cache, and a busy disk that holds back writeback would stall the member for seconds.
func memDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "etcdtest")
	if err != nil {
		return t.TempDir()
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// Stop stops the member and keeps its data. It does nothing if the member is stopped already.
func (m *Member) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

// stopLocked is Stop for callers that hold m.mu.
//
// A member that was started without a quorum is never ready to serve clients, and Close would wait
// for that forever. Its server is therefore stopped first, which ends the wait.
func (m *Member) stopLocked() {
	if m.etcd == nil {
		return
	}
	select {
	case <-m.etcd.Server.ReadyNotify():
	default:
		m.etcd.Server.Stop()
	}
	m.etcd.Close()
	m.etcd = nil
}

// Restart stops the member if it runs, and starts it again with its data and at its URLs. force
// starts it with --force-new-cluster, which makes it the only member of its cluster. Restart does
// not wait until the member is ready, because without a quorum it never is.
func (m *Member) Restart(force bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
	cfg := m.config()
	cfg.ForceNewCluster = force
	e, err := embed.StartEtcd(cfg)
	if err != nil {
		return err
	}
	m.etcd = e
	return nil
}

// serverTLS writes the member's certificate to dir. It is valid for client connections on 127.0.0.1
// and peer connections on peerIP.
func serverTLS(t testing.TB, ca pki.CertKey, name string, peerIP net.IP, dir string) transport.TLSInfo {
	t.Helper()
	ips := []net.IP{net.IPv4(127, 0, 0, 1), peerIP}
	ck, err := pki.IssueLeaf(ca, pki.Leaf{CommonName: name, IPs: ips, Server: true, Client: true}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"ca.crt": ca.Certificate, "member.crt": ck.Certificate, "member.key": ck.Key}
	for file, data := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return transport.TLSInfo{
		CertFile:       filepath.Join(dir, "member.crt"),
		KeyFile:        filepath.Join(dir, "member.key"),
		TrustedCAFile:  filepath.Join(dir, "ca.crt"),
		ClientCertAuth: true,
	}
}

// reserved has the listeners that keep the ports from reserve taken, by address.
var reserved sync.Map

// reserve takes a free port on 127.0.0.1 and returns its address. The port stays taken until
// release frees it for a member or the test ends. If the port were only probed and closed, another
// test or an outgoing connection could take it before the member listens.
func reserve(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	reserved.Store(addr, l)
	t.Cleanup(func() { release("https://" + addr) })
	return addr
}

// release frees the port of the URL if reserve took it, and otherwise does nothing.
func release(rawURL string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	if l, ok := reserved.LoadAndDelete(u.Host); ok {
		l.(net.Listener).Close()
	}
}

// freeForTest releases the port of the URL, so that something can listen on it, but keeps other tests
// from getting it until this one ends. A socket that is bound to the port and does not listen does
// that: the system assigns the port to no one else, but a listener that names the port gets it.
// Without this, another test could take the port while a member is stopped.
func freeForTest(t testing.TB, rawURL string) error {
	t.Helper()
	u := parse(t, rawURL)
	addr, err := netip.ParseAddrPort(u.Host)
	if err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	t.Cleanup(func() { unix.Close(fd) })
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		return err
	}
	release(rawURL)
	return unix.Bind(fd, &unix.SockaddrInet4{Port: int(addr.Port()), Addr: addr.Addr().As4()})
}

func parse(t testing.TB, s string) url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return *u
}

// Silent returns a client URL whose listener accepts connections but never answers, like that of a
// partitioned member.
func Silent(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	return "https://" + l.Addr().String()
}

// Proxy forwards connections to a member's client URL. It delays what the member sends, like a slow
// network. Once paused, it forwards nothing but keeps the connections open, like a network
// partition.
type Proxy struct {
	// URL is the client URL to use instead of the member's.
	URL    string
	delay  time.Duration
	paused chan struct{}
	pause  sync.Once
	closed chan struct{}
}

// NewProxy forwards connections to target, delaying the replies by delay.
func NewProxy(t testing.TB, target string, delay time.Duration) *Proxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := parse(t, target)
	p := &Proxy{URL: "https://" + l.Addr().String(), delay: delay, paused: make(chan struct{}), closed: make(chan struct{})}
	var mu sync.Mutex
	var conns []net.Conn
	track := func(c net.Conn) {
		mu.Lock()
		defer mu.Unlock()
		conns = append(conns, c)
	}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			track(client)
			member, err := net.Dial("tcp", u.Host)
			if err != nil {
				client.Close()
				continue
			}
			track(member)
			go p.forward(member, client, 0)
			go p.forward(client, member, p.delay)
		}
	}()
	t.Cleanup(func() {
		close(p.closed)
		l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	return p
}

// Pause stops forwarding.
func (p *Proxy) Pause() { p.pause.Do(func() { close(p.paused) }) }

// forward copies from src to dst, each chunk delay after it arrived, until the proxy is paused.
func (p *Proxy) forward(dst, src net.Conn, delay time.Duration) {
	type chunk struct {
		data []byte
		at   time.Time
	}
	chunks := make(chan chunk, 1024)
	go func() {
		defer close(chunks)
		for {
			buf := make([]byte, 32*1024)
			n, err := src.Read(buf)
			if n > 0 {
				select {
				case chunks <- chunk{buf[:n], time.Now().Add(delay)}:
				case <-p.closed:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range chunks {
		select {
		case <-time.After(time.Until(c.at)):
		case <-p.closed:
			return
		}
		select {
		case <-p.paused:
			// Hold the connection open without delivering anything.
			<-p.closed
			return
		default:
		}
		if _, err := dst.Write(c.data); err != nil {
			return
		}
	}
}
