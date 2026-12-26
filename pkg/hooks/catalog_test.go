package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCatalogPages(t *testing.T) {
	client := catalogClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Docker-Content-Digest", r.URL.Path)
			return
		}
		switch r.URL.RequestURI() {
		case "/v2/_catalog?n=1000":
			w.Header().Set("Link", `</v2/_catalog?last=z%2Fb&n=1000>; rel="next"`)
			fmt.Fprint(w, `{"repositories":["z/b"]}`)
		case "/v2/_catalog?n=1000&last=z%2Fb":
			fmt.Fprint(w, `{"repositories":["a"]}`)
		case "/v2/a/tags/list?n=1000":
			w.Header().Set("Link", `</v2/a/tags/list?last=v2&n=1000>; rel="next"`)
			fmt.Fprint(w, `{"tags":["v2"]}`)
		case "/v2/a/tags/list?n=1000&last=v2":
			fmt.Fprint(w, `{"tags":["v1"]}`)
		case "/v2/z/b/tags/list?n=1000":
			fmt.Fprint(w, `{"tags":["v3"]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(400)
		}
	})
	images, err := catalogImages(t.Context(), client)
	want := []RegistryImage{{"a", "v1", "/v2/a/manifests/v1"}, {"a", "v2", "/v2/a/manifests/v2"}, {"z/b", "v3", "/v2/z/b/manifests/v3"}}
	if err != nil || !slices.Equal(images, want) {
		t.Fatalf("images %v, error %v", images, err)
	}
}

// TestCatalogNotFound proves that a 404 on the catalog itself is an error, unlike one on a
// repository's tags. Otherwise a broken registry would look like an empty one.
func TestCatalogNotFound(t *testing.T) {
	client := catalogClient(t, http.NotFound)
	if images, err := catalogImages(t.Context(), client); err == nil || !strings.Contains(err.Error(), "404 Not Found") {
		t.Fatalf("images %v, error %v", images, err)
	}
}

func catalogClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	client, err := New(servingOptions(t, registrySocket(t, handler))).registryClient()
	if err != nil || client == nil {
		t.Fatalf("registry client: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestCatalogLoopDenied(t *testing.T) {
	var calls atomic.Int32
	socket := registrySocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		next := "a"
		if r.URL.Query().Get("last") == "a" {
			next = "b"
		}
		w.Header().Set("Link", fmt.Sprintf(`</v2/_catalog?last=%s&n=1000>; rel="next"`, next))
		fmt.Fprint(w, `{"repositories":["repo"]}`)
	}))
	r := runOpts(t, servingOptions(t, socket), "registry-catalog", nil)
	if !denied(r, ReasonCatalogLimit) || !strings.Contains(r.GetMessage(), "repeated") || calls.Load() != 3 || r.GetFacts() != nil {
		t.Fatalf("response %v after %d requests", r, calls.Load())
	}
}

func TestCatalogLimits(t *testing.T) {
	for _, tc := range []struct {
		name, body              string
		pages, bytes, remaining int
	}{
		{"large page", `{"tags":[]}` + strings.Repeat(" ", maxPageBytes), 0, 0, maxTags},
		{"total bytes", `{"tags":[]}`, 0, maxListingBytes - 5, maxTags},
		{"total pages", `{"tags":[]}`, maxPages, 0, maxTags},
		{"total tags", `{"tags":["a","b"]}`, 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := catalogClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) })
			scan := catalogScan{client: client, pages: tc.pages, bytes: tc.bytes}
			if got, err := scan.list(t.Context(), "/v2/a/tags/list", "tags", tc.remaining); got != nil || !errors.Is(err, errCatalogLimit) {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestCatalogTagBudgetBeforeDigestLookups(t *testing.T) {
	client := catalogClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/_catalog":
			fmt.Fprint(w, `{"repositories":["a","b"]}`)
		case "/v2/a/tags/list":
			json.NewEncoder(w).Encode(map[string][]string{"tags": make([]string, maxTags)})
		case "/v2/b/tags/list":
			fmt.Fprint(w, `{"tags":["one"]}`)
		default:
			t.Errorf("unexpected lookup %s", r.URL)
		}
	})
	if got, err := catalogImages(t.Context(), client); got != nil || !errors.Is(err, errCatalogLimit) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestCatalogDigestCancellation(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := catalogClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == digestWorkers {
			cancel()
		}
		<-r.Context().Done()
	})
	err := resolveImages(ctx, client, make([]RegistryImage, 100))
	if !errors.Is(err, context.Canceled) || calls.Load() != digestWorkers {
		t.Fatalf("%d requests, error %v", calls.Load(), err)
	}
}

func TestCatalogOutputLimit(t *testing.T) {
	images := make([]RegistryImage, maxTags)
	for i := range images {
		images[i] = RegistryImage{Repository: strings.Repeat("a", 200), Tag: fmt.Sprint(i), Digest: "sha256:" + strings.Repeat("b", 64)}
	}
	if err := checkCatalogSize(images); !errors.Is(err, errCatalogLimit) {
		t.Fatalf("expected output limit, got %v", err)
	}
	if err := checkCatalogSize(images[:1]); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogInvalidLink(t *testing.T) {
	for _, link := range []string{`</v2/other?last=x>; rel="next"`, `</v2/_catalog?n=1000>; rel="next"`} {
		client := catalogClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", link)
			fmt.Fprint(w, `{"repositories":[]}`)
		})
		if got, err := catalogImages(t.Context(), client); got != nil || !errors.Is(err, errCatalogLimit) {
			t.Fatalf("link %q: %v, %v", link, got, err)
		}
	}
}
