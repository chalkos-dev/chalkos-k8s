package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/trustlists"

	"github.com/chalkos-dev/chalkos-k8s/pkg/registry"
	"github.com/chalkos-dev/chalkos-k8s/pkg/registry/registrytest"
)

// TestRun proves that run reports ready to systemd once its port accepts TLS handshakes, that the
// catalog command reads the catalog over the socket, and that run returns no error when its context
// ends.
func TestRun(t *testing.T) {
	now := time.Now()
	clusterCA, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	nodeIssuer, err := pki.NewNodeIssuer(clusterCA, "lab", now)
	if err != nil {
		t.Fatal(err)
	}
	node, err := pki.IssueNode(nodeIssuer, pki.NodeNames{CommonName: "n1", IPs: []net.IP{net.IPv4(127, 0, 0, 1)}}, now)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c := registrytest.Files(t, dir, clusterCA, nodeIssuer, node, trustlists.File{})
	socket := filepath.Join(dir, "notify")
	notify, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer notify.Close()
	t.Setenv("NOTIFY_SOCKET", socket)
	s, err := registry.New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registrySocket := filepath.Join(dir, "registry.sock")
	// Leave a stale socket, as a stopped registry does. listenLocal must replace it.
	if err := os.WriteFile(registrySocket, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	local, err := listenLocal(registrySocket)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(registrySocket); err != nil || info.Mode().Perm() != 0o660 {
		t.Errorf("the socket: %v, %v; want mode 0660", info, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, l, local, s) }()
	buf := make([]byte, 64)
	n, err := notify.Read(buf)
	if err != nil || string(buf[:n]) != "READY=1" {
		t.Fatalf("the notification: %q, %v", buf[:n], err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(clusterCA.Certificate))
	conn, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{RootCAs: roots, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatalf("a handshake once ready: %v", err)
	}
	if p := conn.ConnectionState().NegotiatedProtocol; p != "h2" {
		t.Errorf("negotiated %q, want h2", p)
	}
	conn.Close()
	var out bytes.Buffer
	if err := command(ctx, []string{"catalog", registrySocket}, &out); err != nil || strings.TrimSpace(out.String()) != `{"repositories":[]}` {
		t.Errorf("catalog = %q, %v", out.String(), err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("run after its context ended: %v", err)
	}
}

// TestCommand proves that command rejects unknown command lines, serve without the credential
// files, and serve with reader CAs it cannot read.
func TestCommand(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{nil, {"serve", "extra"}, {"serve", "--nope"}, {"catalog"}} {
		if err := command(t.Context(), args, &out); !errors.Is(err, errUsage) {
			t.Errorf("%q: %v, want the usage", args, err)
		}
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	if err := command(t.Context(), []string{"serve"}, &out); err == nil || !strings.Contains(err.Error(), "no credentials directory") {
		t.Errorf("serve without credentials: %v", err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", t.TempDir())
	if err := command(t.Context(), []string{"serve", "--storage", t.TempDir()}, &out); err == nil || !strings.Contains(err.Error(), "the node's credential") {
		t.Errorf("serve with empty credentials: %v", err)
	}

	now := time.Now()
	clusterCA, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	nodeIssuer, err := pki.NewNodeIssuer(clusterCA, "lab", now)
	if err != nil {
		t.Fatal(err)
	}
	node, err := pki.IssueNode(nodeIssuer, pki.NodeNames{CommonName: "n1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c := registrytest.Files(t, dir, clusterCA, nodeIssuer, node, trustlists.File{})
	bad := filepath.Join(dir, "reader-cas.pem")
	if err := os.WriteFile(bad, []byte("edge"), 0o644); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{filepath.Join(dir, "missing.pem"): "missing.pem", bad: "reader CAs: "} {
		args := []string{"serve", "--storage", c.Storage, "--credentials", c.Credentials, "--trust", c.Trust, "--reader-cas", file}
		if err := command(t.Context(), args, &out); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("serve --reader-cas %s: %v, want %q", file, err, want)
		}
	}
}
