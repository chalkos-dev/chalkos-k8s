// The comments // --8<-- mark the section the docs include.

// Package registry is the cluster registry of chalkos-k8s: distribution's registry handlers with
// their filesystem storage, served over TLS with the node certificate.
//
// Certificates decide what a client may do:
//   - A certificate of the cluster CA may read. It can be a node's or a client file's of any role.
//   - One of the admin role may also write, delete and collect garbage.
//   - A certificate that the node's revocation list or retired names refuse may do nothing, as in
//     chalkd.
//   - A certificate of a reader CA, another cluster's CA in the ClusterRegistry document, may only
//     read. The node's lists do not apply to it.
//
// The registry reads the node's trust at each request, from the files that chalkd keeps current. A
// rotation of the cluster CA or a revocation therefore needs no restart.
//
// Images are only deleted on request, and garbage is only collected on request.
//
// A Unix socket on the node serves reads, deletions by digest and garbage collection without a
// certificate. Its file mode decides who can connect.
package registry

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/distribution/distribution/v3"
	"github.com/distribution/distribution/v3/configuration"
	"github.com/distribution/distribution/v3/registry/handlers"
	"github.com/distribution/distribution/v3/registry/storage"
	storagedriver "github.com/distribution/distribution/v3/registry/storage/driver"
	"github.com/distribution/distribution/v3/registry/storage/driver/factory"
	// Registers the filesystem driver, the only storage driver in use.
	_ "github.com/distribution/distribution/v3/registry/storage/driver/filesystem"
	"github.com/sirupsen/logrus"

	"github.com/chalkos-dev/chalkos/pkg/nodetrust"
	"github.com/chalkos-dev/chalkos/pkg/pki"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/clusterregistry"
)

// GCPath is the path that starts a garbage collection, with a POST by an admin or over the socket.
const GCPath = clusterregistry.GCPath

// WriteIdle is how long a write may send no data before the registry ends it, so that a stalled
// upload does not block a collection.
const WriteIdle = 5 * time.Minute

// GCResult is the answer to a collection.
type GCResult = clusterregistry.GCResult

// ErrCollecting means that another collection is already running.
var ErrCollecting = errors.New("the registry is collecting garbage already")

// Config says where the registry stores its images and finds the node's certificate and trust.
type Config struct {
	// Storage is the directory of the images.
	Storage string
	// Credentials is the directory with the node's key and certificate, usually
	// $CREDENTIALS_DIRECTORY of a unit that is granted the pseudo-material node. New reads them
	// once. A renewal creates a new key, and chalkd then restarts the unit.
	Credentials string
	// Trust is the directory with the node's public trust, nodetrust.Dir on a node. It has the
	// cluster CAs that client certificates are verified against, and the revocation list and
	// retired names, which refuse certificates by name as in chalkd. The registry reads it at every
	// request.
	Trust string
	// ReaderCAs is a PEM bundle of other clusters' CAs whose certificates may read. It may be
	// empty.
	ReaderCAs string
}

// Server is the registry. It is an http.Handler and must be served with TLSConfig.
type Server struct {
	app       http.Handler
	driver    storagedriver.StorageDriver
	namespace distribution.Namespace
	storage   string
	// Writes take the read lock and a collection takes the write lock. A write that cannot get the
	// lock at once is refused and does not wait for the collection.
	writes     sync.RWMutex
	collecting atomic.Bool
	cert       tls.Certificate
	// trust is the directory of the node's public trust.
	trust string
	// readers are the reader CAs; nil for none.
	readers *x509.CertPool
}

// New returns the registry for c. Deletion is enabled, so that explicit deletes work. There is no
// blob descriptor cache, because it could still list a blob that a collection has removed, and the
// blob would then not be uploaded again.
func New(ctx context.Context, c Config) (*Server, error) {
	cert, err := nodetrust.Credential(c.Credentials)
	if err != nil {
		return nil, err
	}
	// The trust is read at each request. Read it once here, so that unreadable trust fails the
	// start and not every request.
	if _, err := nodetrust.Load(c.Trust); err != nil {
		return nil, err
	}
	var readers *x509.CertPool
	if strings.TrimSpace(c.ReaderCAs) != "" {
		if readers, err = pki.BundlePool(c.ReaderCAs); err != nil {
			return nil, fmt.Errorf("reader CAs: %w", err)
		}
	}
	cfg := &configuration.Configuration{
		Storage: configuration.Storage{
			"filesystem": configuration.Parameters{"rootdirectory": c.Storage},
			"delete":     configuration.Parameters{"enabled": true},
			// Once a day, remove uploads that started more than a week ago and never finished. This
			// is distribution's default and never removes an image.
			"maintenance": configuration.Parameters{"uploadpurging": map[any]any{
				"enabled": true, "age": "168h", "interval": "24h", "dryrun": false,
			}},
		},
	}
	// Signs the state of uploads in progress. A random secret is enough, because one process serves
	// them all.
	cfg.HTTP.Secret = rand.Text()
	// Distribution's config parser sets these defaults, but a config built in Go does not get them.
	// With 0 entries, the catalog refuses every client that asks for a page size.
	cfg.Catalog.MaxEntries = 1000
	cfg.Tags.MaxTags = 1000
	app := handlers.NewApp(ctx, cfg)
	// The app does not expose its storage driver, so the collection needs its own.
	driver, err := factory.Create(ctx, "filesystem", map[string]any{"rootdirectory": c.Storage})
	if err != nil {
		return nil, err
	}
	namespace, err := storage.NewRegistry(ctx, driver, storage.EnableDelete)
	if err != nil {
		return nil, err
	}
	return &Server{app: app, driver: driver, namespace: namespace, storage: c.Storage, cert: *cert, trust: c.Trust, readers: readers}, nil
}

// TLSConfig returns the config to serve the node certificate over HTTP/2 or HTTP/1.1. It asks
// clients for a certificate, but each request verifies it against the node's trust at that time. A
// client without a certificate completes the handshake, so that ServeHTTP can refuse its requests
// with an explanation.
func (s *Server) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{s.cert},
		ClientAuth:   tls.RequestClientCert,
		NextProtos:   []string{"h2", "http/1.1"},
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == GCPath {
		s.serveCollect(w, r)
		return
	}
	if read(r) {
		if status, err := s.client(w, r, "reading", pki.RoleReader); err != nil {
			writeError(w, status, "DENIED", err.Error())
			return
		}
		s.serveRead(w, r)
		return
	}
	if status, err := s.client(w, r, "writing to", pki.RoleAdmin); err != nil {
		writeError(w, status, "DENIED", err.Error())
		return
	}
	if !s.writes.TryRLock() {
		writeError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "the registry is collecting garbage; write again once it finished")
		return
	}
	defer s.writes.RUnlock()
	r.Body = idleBody{r.Body, http.NewResponseController(w)}
	s.app.ServeHTTP(w, r)
}

// read reports whether r only reads: a GET or a HEAD.
func read(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// serveRead serves a read. It ignores Basic credentials: containerd sends a host's Registry
// credentials to its mirror endpoints too, but they mean nothing here.
func (s *Server) serveRead(w http.ResponseWriter, r *http.Request) {
	r.Header.Del("Authorization")
	s.app.ServeHTTP(w, r)
}

// client refuses a request unless its certificate of the cluster CA grants the role need. what
// describes the request. pki.RoleReader accepts any node or client certificate; pki.RoleAdmin
// accepts only a client certificate of the admin role. pki.ClientRole treats every certificate of
// the node issuer as a node's, whatever its Organization, so no node can write.
//
// It verifies the certificate at each request, against the node's current trust and in the same way
// as chalkd. A verification at the handshake would stay valid for as long as the client keeps the
// connection. On a failure the connection is closed, so that the client starts with a new
// handshake.
//
// Revoked and retired nodes and clients are always refused. A read whose certificate does not
// verify against the cluster CAs is checked against the reader CAs, to which the lists do not
// apply. A write never is.
func (s *Server) client(w http.ResponseWriter, r *http.Request, what string, need pki.Role) (int, error) {
	needs := what + " the registry needs a client certificate of the admin role"
	if need == pki.RoleReader {
		needs = what + " the registry needs a certificate of the cluster CA, a node's or a client file's, or of a reader CA"
	}
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return http.StatusUnauthorized, errors.New(needs)
	}
	trust, err := nodetrust.Load(s.trust)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	roots := x509.NewCertPool()
	for _, ca := range trust.ClusterCAs {
		roots.AddCert(ca)
	}
	// --8<-- [start:check]
	chains, err := pki.VerifyClient(r.TLS.PeerCertificates, roots, time.Now())
	if err != nil && need == pki.RoleReader && s.readers != nil {
		if _, rerr := pki.VerifyClient(r.TLS.PeerCertificates, s.readers, time.Now()); rerr == nil {
			return 0, nil
		}
	}
	if err != nil {
		w.Header().Set("Connection", "close")
		return http.StatusUnauthorized, fmt.Errorf("%s; this one does not verify: %w", needs, err)
	}
	if err := trust.Lists.Refuses(chains[0][0]); err != nil {
		w.Header().Set("Connection", "close")
		return http.StatusForbidden, fmt.Errorf("%s; this one is revoked: %w", needs, err)
	}
	role, ok := pki.ClientRole(chains)
	if !ok || !(role.Allows(need) || need == pki.RoleReader && role == pki.RoleNode) {
		return http.StatusForbidden, fmt.Errorf("%s, not of %q", needs, role)
	}
	return 0, nil
	// --8<-- [end:check]
}

// Local returns the handler for a Unix socket on the node. It asks for no certificate, because the
// socket's file mode decides who can connect. The hooks of the cluster registry's operations use
// it, so it serves reads, deletions of a manifest by its digest, and collections. It refuses
// uploads, which need TLS and a client certificate of the admin role.
func (s *Server) Local() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case read(r):
			s.serveRead(w, r)
		case r.URL.Path == GCPath:
			s.collect(w, r)
		case r.Method == http.MethodDelete && manifestByDigest.MatchString(r.URL.Path):
			if !s.writes.TryRLock() {
				writeError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "the registry is collecting garbage; delete again once it finished")
				return
			}
			defer s.writes.RUnlock()
			s.app.ServeHTTP(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the registry's socket serves reads, deletions of manifests by digest and collections; push over TLS with a client certificate of the admin role")
		}
	})
}

// manifestByDigest matches the path of a manifest with a digest.
var manifestByDigest = regexp.MustCompile(`^/v2/.+/manifests/sha256:[0-9a-f]{64}$`)

// idleBody ends a write if its client sends nothing for WriteIdle, so that a waiting collection can
// start.
type idleBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b idleBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(WriteIdle))
	return b.ReadCloser.Read(p)
}

func (s *Server) serveCollect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "collect garbage with POST")
		return
	}
	if status, err := s.client(w, r, "writing to", pki.RoleAdmin); err != nil {
		writeError(w, status, "DENIED", err.Error())
		return
	}
	s.collect(w, r)
}

// collect runs a collection for a request and answers with the bytes it freed.
func (s *Server) collect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "collect garbage with POST")
		return
	}
	// Finish the collection even if the client disconnects.
	freed, err := s.Collect(context.WithoutCancel(r.Context()))
	switch {
	case errors.Is(err, ErrCollecting):
		writeError(w, http.StatusConflict, "UNAVAILABLE", err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, "UNKNOWN", err.Error())
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(GCResult{FreedBytes: freed})
	}
}

// Collect removes the blobs that no manifest references and returns the bytes it freed. It keeps
// untagged manifests. It first waits for running writes, which end after WriteIdle without data.
// New writes are refused while it runs; reads continue.
//
// It does not know about pushes that are between two requests:
//   - If a push has uploaded blobs but not its manifest, the manifest fails on the missing blobs
//     and the image has to be pushed again.
//   - An upload that began before the collection and finishes after it leaves a blob. The next
//     collection frees it unless a manifest references it.
func (s *Server) Collect(ctx context.Context) (int64, error) {
	if !s.collecting.CompareAndSwap(false, true) {
		return 0, ErrCollecting
	}
	defer s.collecting.Store(false)
	s.writes.Lock()
	defer s.writes.Unlock()
	// MarkAndSweep fails if these directories do not exist. The first push would create them.
	for _, dir := range []string{"repositories", "blobs"} {
		if err := os.MkdirAll(filepath.Join(s.storage, "docker/registry/v2", dir), 0o700); err != nil {
			return 0, err
		}
	}
	before, err := usage(s.storage)
	if err != nil {
		return 0, err
	}
	if err := storage.MarkAndSweep(ctx, s.driver, s.namespace, storage.GCOpts{RemoveUntagged: false, Quiet: true}); err != nil {
		return 0, fmt.Errorf("collect garbage: %w", err)
	}
	after, err := usage(s.storage)
	if err != nil {
		return 0, err
	}
	return before - after, nil
}

// usage returns the size of the regular files below dir. It skips uploads in progress, because the
// upload purger may remove them while a collection runs.
func usage(dir string) (int64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && d.Name() == "_uploads":
			return fs.SkipDir
		case !d.Type().IsRegular():
			return nil
		}
		info, err := d.Info()
		if err == nil {
			n += info.Size()
		}
		return err
	})
	return n, err
}

// writeError writes an error in the format of the distribution spec.
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": message}}})
}

// QuietLogs limits the process's logrus logger, which distribution's handlers use, to warnings and
// errors. A request is only logged if the registry itself failed. Anyone can make requests that are
// refused, and containerd's mirror lookups ask for missing images all the time.
func QuietLogs() {
	logrus.SetLevel(logrus.WarnLevel)
	logrus.SetFormatter(quiet{logrus.StandardLogger().Formatter})
}

// quiet drops the lines of requests, which have a request ID, unless their status is 500 or above.
type quiet struct{ logrus.Formatter }

func (q quiet) Format(e *logrus.Entry) ([]byte, error) {
	if _, ok := e.Data["http.request.id"]; ok {
		if status, _ := e.Data["http.response.status"].(int); status < http.StatusInternalServerError {
			return nil, nil
		}
	}
	return q.Formatter.Format(e)
}

// ErrorLog returns a logger for the http.Server that writes to w but drops failed TLS handshakes,
// which anyone who connects can cause.
func ErrorLog(w io.Writer) *log.Logger {
	return log.New(handshakes{w}, "", 0)
}

type handshakes struct{ w io.Writer }

func (h handshakes) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("http: TLS handshake error")) {
		return len(p), nil
	}
	return h.w.Write(p)
}
