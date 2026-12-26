// Command chalkos-k8s-registry serves the cluster registry of pkg/registry over TLS on every
// address of the node, and without client certificates on a Unix socket. Its catalog command
// is the diagnostic that lists the stored images.
//
// It runs as its own system user. The node's key and certificate come from the unit's credentials
// and are read once, at the start; chalkd restarts the unit when it renews them. The node's public
// trust is read from chalkd's files at every request.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/daemon"

	"github.com/chalkos-dev/chalkos/pkg/nodetrust"

	"github.com/chalkos-dev/chalkos-k8s/pkg/registry"
)

const usage = `usage: chalkos-k8s-registry serve [--port PORT] [--socket SOCKET] [--storage DIR] [--credentials DIR] [--trust DIR] [--reader-cas FILE]
       chalkos-k8s-registry catalog SOCKET

serve serves the registry on PORT of every address of both families, 5000 unless given, over
TLS with the node's certificate and key from the credentials directory, $CREDENTIALS_DIRECTORY
unless given. It verifies client certificates against the cluster CAs of the node's trust in
--trust, /run/chalkos/node unless given, refuses those its revocation list and retired names
refuse, and keeps the images in DIR, /var/lib/k8s-registry unless given. With --reader-cas it
also serves reads to certificates of the CAs in the PEM file FILE, which may be empty, and to
which the node's lists do not apply. With --socket it also serves reads, deletions of manifests by
digest and garbage collection without a certificate on the Unix socket SOCKET, which its group may
connect to.
catalog prints the repositories of the registry whose socket is SOCKET.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := command(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "chalkos-k8s-registry: "+err.Error())
		if errors.Is(err, errUsage) {
			fmt.Fprintln(os.Stderr, usage)
		}
		os.Exit(1)
	}
}

// errUsage reports an unknown command line; main then prints the usage.
var errUsage = errors.New("unknown command line")

// command runs the command line args.
func command(ctx context.Context, args []string, stdout io.Writer) error {
	switch {
	case len(args) == 2 && args[0] == "catalog":
		return get(ctx, stdout, args[1], "/v2/_catalog")
	case len(args) > 0 && args[0] == "serve":
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		port := fs.Int("port", 5000, "")
		socket := fs.String("socket", "", "")
		c := registry.Config{}
		fs.StringVar(&c.Storage, "storage", "/var/lib/k8s-registry", "")
		fs.StringVar(&c.Credentials, "credentials", os.Getenv("CREDENTIALS_DIRECTORY"), "")
		fs.StringVar(&c.Trust, "trust", nodetrust.Dir, "")
		readerCAs := fs.String("reader-cas", "", "")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
			return errUsage
		}
		if c.Credentials == "" {
			return errors.New("no credentials directory; give --credentials")
		}
		if *readerCAs != "" {
			data, err := os.ReadFile(*readerCAs)
			if err != nil {
				return err
			}
			c.ReaderCAs = string(data)
		}
		registry.QuietLogs()
		// Without readable credentials the process exits, and systemd restarts it after the unit's
		// restart delay. The journal gets one line per attempt.
		s, err := registry.New(ctx, c)
		if err != nil {
			return err
		}
		l, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(*port)))
		if err != nil {
			return err
		}
		var local net.Listener
		if *socket != "" {
			if local, err = listenLocal(*socket); err != nil {
				l.Close()
				return err
			}
		}
		return run(ctx, l, local, s)
	}
	return errUsage
}

// listenLocal listens on the Unix socket path, which only its owner and group may connect to. It
// first removes the socket a stopped registry left behind.
func listenLocal(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// run serves s on l, and its handler for the Unix socket on local unless that is nil, until ctx
// ends. The journal gets the warnings and errors of the distribution library. Client mistakes, such
// as a pull of a missing image, and failed TLS handshakes are not logged.
func run(ctx context.Context, l, local net.Listener, s *registry.Server) error {
	// The unit is Type=notify, so systemctl start returns only once the port is open. Effects that
	// run after the registry's rely on that. Outside systemd this does nothing.
	if _, err := daemon.SdNotify(false, daemon.SdNotifyReady); err != nil {
		l.Close()
		if local != nil {
			local.Close()
		}
		return err
	}
	srv := &http.Server{
		Handler:           s,
		TLSConfig:         s.TLSConfig(),
		ReadHeaderTimeout: 30 * time.Second,
		// Close idle connections after two minutes.
		IdleTimeout: 2 * time.Minute,
		ErrorLog:    registry.ErrorLog(os.Stderr),
	}
	servers := []*http.Server{srv}
	errs := make(chan error, 2)
	go func() { errs <- srv.ServeTLS(l, "", "") }()
	if local != nil {
		lsrv := &http.Server{
			Handler:           s.Local(),
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          registry.ErrorLog(os.Stderr),
		}
		servers = append(servers, lsrv)
		go func() { errs <- lsrv.Serve(local) }()
	}
	// Stop both servers when ctx ends or when either of them fails.
	running := len(servers)
	var err error
	select {
	case <-ctx.Done():
	case err = <-errs:
		running--
	}
	for _, srv := range servers {
		srv.Shutdown(context.Background())
	}
	for ; running > 0; running-- {
		<-errs
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// get prints the response of the registry behind socket for path. It uses the socket because the
// diagnostic that calls it has no access to the node certificate or the cluster CA. Its group
// membership lets it connect.
func get(ctx context.Context, w io.Writer, socket, path string) error {
	var d net.Dialer
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		}},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://registry"+path, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the registry does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("the registry answers %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	_, err = io.Copy(w, resp.Body)
	return err
}
