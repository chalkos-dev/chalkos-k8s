package hooks

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestRegistryHookConnections proves that the catalog uses one connection for the repositories, the
// tags and the manifest, and closes it on return. Each hook owns its client.
func TestRegistryHookConnections(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     map[string]any
		requests int
	}{
		{"registry-catalog", nil, 3},
		{"registry-delete", map[string]any{"image": "a/b:1"}, 2},
		{"registry-gc", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "r.sock")
			l, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			var opened, requests atomic.Int32
			var fail atomic.Bool
			closed := make(chan struct{}, 8)
			srv := &http.Server{
				ConnState: func(_ net.Conn, state http.ConnState) {
					switch state {
					case http.StateNew:
						opened.Add(1)
					case http.StateClosed:
						closed <- struct{}{}
					}
				},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if fail.Load() {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					switch r.Method {
					case http.MethodGet:
						if r.URL.Path == "/v2/_catalog" {
							fmt.Fprint(w, `{"repositories":["a/b"]}`)
						} else {
							fmt.Fprint(w, `{"tags":["1"]}`)
						}
					case http.MethodHead:
						w.Header().Set("Docker-Content-Digest", "sha256:abc")
					case http.MethodDelete:
						w.WriteHeader(http.StatusAccepted)
					case http.MethodPost:
						fmt.Fprint(w, `{"freedBytes":1}`)
					}
				}),
			}
			go srv.Serve(l)
			t.Cleanup(func() { srv.Close() })
			o := servingOptions(t, socket)
			for i := 1; i <= 4; i++ {
				fail.Store(i == 4)
				resp := runOpts(t, o, tc.name, tc.args)
				want := tc.requests
				if fail.Load() {
					want = 1
					if resp.GetRetryAfter() == nil {
						t.Fatalf("expected retry, got %v", resp)
					}
				} else if !ok(resp) {
					t.Fatalf("hook failed: %v", resp)
				}
				if got := requests.Swap(0); int(got) != want || int(opened.Load()) != i {
					t.Fatalf("call %d: %d requests, %d connections total", i, got, opened.Load())
				}
				select {
				case <-closed:
				case <-time.After(3 * time.Second):
					t.Fatalf("call %d left its connection open", i)
				}
			}
		})
	}
}
