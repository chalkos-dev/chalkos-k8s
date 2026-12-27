package etcdtest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
	"go.uber.org/zap"

	"github.com/chalkos-dev/chalkos/pkg/testwait"
)

// If another listener took the port, etcd fails with EADDRINUSE. start then tries again on new
// ports.
func TestStartEtcdOnATakenPort(t *testing.T) {
	ca := NewCA(t)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	peerURL := PeerURL(t)
	m, err := startEtcd(t, ca, "m1", peerURL, peerURL, "https://"+taken.Addr().String(), "m1="+peerURL, embed.ClusterStateFlagNew)
	if err == nil {
		m.Stop()
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("start on a taken port: %v, want EADDRINUSE", err)
	}
}

// A reserved port stays taken until it is released.
func TestReserve(t *testing.T) {
	addr := reserve(t)
	if l, err := net.Listen("tcp", addr); err == nil {
		l.Close()
		t.Fatal("a reserved port was free")
	}
	release("https://" + addr)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("a released port: %v", err)
	}
	l.Close()
}

// UnusedURL refuses connections, and the test itself can listen at it.
func TestUnusedURL(t *testing.T) {
	u, err := url.Parse(UnusedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	if conn, err := net.Dial("tcp", u.Host); !errors.Is(err, syscall.ECONNREFUSED) {
		if err == nil {
			conn.Close()
		}
		t.Errorf("a connection to an unused URL: %v, want ECONNREFUSED", err)
	}
	l, err := net.Listen("tcp", u.Host)
	if err != nil {
		t.Fatalf("listen at an unused URL: %v", err)
	}
	l.Close()
}

// A member that starts again without a quorum never becomes ready. It can still be stopped. Started
// with --force-new-cluster, it is the only member, with its IDs and data. After that it also starts
// without the flag.
func TestRestartWithoutAQuorum(t *testing.T) {
	t.Parallel()
	ca := NewCA(t)
	m := StartNew(t, ca, "m1")
	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{m.ClientURL}, TLS: ClientTLS(t, ca), Logger: zap.NewNop()})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := cli.Put(ctx, "/key", "kept"); err != nil {
		t.Fatal(err)
	}
	before, err := cli.MemberList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.MemberAdd(ctx, []string{UnusedURL(t)}); err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(false); err != nil {
		t.Fatal(err)
	}
	// etcd has no event for a member that cannot become ready, so this only sees one that does so
	// at once. The rest of the test does not depend on how long it waits.
	select {
	case <-m.etcd.Server.ReadyNotify():
		t.Fatal("a member without a quorum became ready")
	case <-time.After(500 * time.Millisecond):
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		m.Stop()
	}()
	select {
	case <-stopped:
	case <-time.After(time.Minute):
		t.Fatal("a member without a quorum did not stop")
	}
	for _, force := range []bool{true, false} {
		if err := m.Restart(force); err != nil {
			t.Fatalf("start with force %v: %v", force, err)
		}
		testwait.Eventually(t, fmt.Sprintf("the member started with force %v", force), func() bool {
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			list, err := cli.MemberList(rctx)
			if err != nil {
				return false
			}
			if len(list.Members) != 1 || list.Members[0].ID != before.Members[0].ID || list.Header.ClusterId != before.Header.ClusterId {
				t.Fatalf("started with force %v: %v, want %v", force, list, before)
			}
			return true
		})
		if got, err := cli.Get(ctx, "/key"); err != nil || len(got.Kvs) != 1 || string(got.Kvs[0].Value) != "kept" {
			t.Errorf("started with force %v: the key is %v, %v", force, got, err)
		}
	}
}
