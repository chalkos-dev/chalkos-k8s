package hooks

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/chalkos-dev/chalkos/pkg/pki"

	"github.com/chalkos-dev/chalkos-k8s/pkg/registry"
	"github.com/chalkos-dev/chalkos-k8s/pkg/registry/registrytest"
)

// serveRegistry serves a cluster registry with two images, pushed with an admin's client
// certificate: one as ref, and another by its digest alone, which makes a repository without tags.
// It returns the socket and the digest of ref's image.
func serveRegistry(t *testing.T, ref string) (socket, digest string) {
	t.Helper()
	now := time.Now()
	clusterCA, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	r := registrytest.Start(t, clusterCA, false, nil)
	admin, err := pki.IssueClient(clusterCA, "admin", pki.RoleAdmin, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := name.NewTag(r.Host + "/" + ref)
	if err != nil {
		t.Fatal(err)
	}
	tagged, digest := randomImage(t)
	untagged, untaggedDigest := randomImage(t)
	untaggedRef := tag.Registry.Repo("docker.io/library/untagged").Digest(untaggedDigest)
	for pushRef, img := range map[name.Reference]v1.Image{tag: tagged, untaggedRef: untagged} {
		if err := remote.Write(pushRef, img, remote.WithTransport(r.Transport(t, &admin))); err != nil {
			t.Fatal(err)
		}
	}
	return registrySocket(t, r.Local()), digest
}

// randomImage returns an image with random content and its digest.
func randomImage(t *testing.T) (img v1.Image, digest string) {
	t.Helper()
	img, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return img, hash.String()
}

// servingOptions returns the options of the hooks on a node that serves the cluster registry at
// socket.
func servingOptions(t *testing.T, socket string) Options {
	t.Helper()
	envFile := filepath.Join(t.TempDir(), "registry.env")
	if err := os.WriteFile(envFile, []byte("PORT=5000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return Options{RegistrySocket: socket, RegistryEnv: envFile}
}

func registrySocket(t *testing.T, handler http.Handler) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "registry.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// TestRegistryHooks proves that registry-catalog lists the tags with their digests and passes over
// a repository without tags, that registry-delete removes an image by its tag, and that registry-gc
// then frees its blobs.
func TestRegistryHooks(t *testing.T) {
	socket, digest := serveRegistry(t, "docker.io/library/busybox:1.37")
	o := servingOptions(t, socket)
	r := runOpts(t, o, "registry-catalog", nil)
	images, _ := r.GetFacts().AsMap()["images"].([]any)
	want := map[string]any{"repository": "docker.io/library/busybox", "tag": "1.37", "digest": digest}
	if !ok(r) || len(images) != 1 || !equalMaps(images[0].(map[string]any), want) {
		t.Fatalf("registry-catalog: %v", r)
	}
	r = runOpts(t, o, "registry-delete", map[string]any{"image": "docker.io/library/busybox:1.37"})
	if !ok(r) || r.GetMessage() != "deleted docker.io/library/busybox@"+digest+" and its tags" {
		t.Errorf("registry-delete: %v", r)
	}
	r = runOpts(t, o, "registry-delete", map[string]any{"image": "docker.io/library/busybox@" + digest})
	if !ok(r) || r.GetMessage() != "holds no docker.io/library/busybox@"+digest {
		t.Errorf("registry-delete again: %v", r)
	}
	if r := runOpts(t, o, "registry-catalog", nil); !ok(r) || len(r.GetFacts().AsMap()["images"].([]any)) != 0 {
		t.Errorf("registry-catalog after the deletion: %v", r)
	}
	r = runOpts(t, o, "registry-gc", nil)
	if freed, _ := r.GetFacts().AsMap()["freedBytes"].(float64); !ok(r) || freed == 0 || !strings.HasPrefix(r.GetMessage(), "freed ") {
		t.Errorf("registry-gc: %v", r)
	}
	if r := runOpts(t, o, "registry-delete", map[string]any{"image": "docker.io/library/busybox"}); !denied(r, ReasonBadImage) {
		t.Errorf("registry-delete without a tag: %v", r)
	}
}

// registryHookArgs has arguments for each registry hook, by the hook's name.
var registryHookArgs = map[string]map[string]any{"registry-catalog": nil, "registry-delete": {"image": "a/b:1"}, "registry-gc": nil}

// TestRegistryHooksNotServing proves that the registry hooks answer OK and change nothing on a node
// that serves no cluster registry.
func TestRegistryHooksNotServing(t *testing.T) {
	dir := t.TempDir()
	o := Options{RegistrySocket: filepath.Join(dir, "none.sock"), RegistryEnv: filepath.Join(dir, "none.env")}
	for hookName, args := range registryHookArgs {
		if r := runOpts(t, o, hookName, args); !ok(r) || r.GetMessage() != notServing {
			t.Errorf("%s: %v", hookName, r)
		}
	}
}

// TestRegistryHooksStopped proves that the registry hooks answer RETRY on a node that serves the
// cluster registry while the registry is stopped. systemd removes the socket then.
func TestRegistryHooksStopped(t *testing.T) {
	o := servingOptions(t, filepath.Join(t.TempDir(), "none.sock"))
	for hookName, args := range registryHookArgs {
		if r := runOpts(t, o, hookName, args); r.GetRetryAfter() == nil || !strings.HasPrefix(r.GetMessage(), "the registry does not answer: ") {
			t.Errorf("%s: %v", hookName, r)
		}
	}
}

func equalMaps(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func init() {
	// Do not log the requests that the registry is meant to refuse.
	registry.QuietLogs()
}
