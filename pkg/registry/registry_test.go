package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/chalkos-dev/chalkos-k8s/pkg/registry"
	"github.com/chalkos-dev/chalkos-k8s/pkg/registry/registrytest"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/trustlists"
)

func init() {
	// Do not log the requests that the registry is meant to refuse.
	registry.QuietLogs()
}

// testRegistry is a registry with one client of each kind:
//   - "anyone" has no certificate.
//   - "admin" and "reader" have client certificates of those roles.
//   - "node" has the registry's own node certificate.
//   - "node admin" has a certificate of the node issuer whose Organization claims the admin role.
//   - "e2e" is a node that also sends Basic credentials, as containerd does for a host's Registry.
//   - "basic" sends Basic credentials but has no certificate.
type testRegistry struct {
	*registrytest.Registry
	clusterCA pki.CertKey
	clients   map[string]http.RoundTripper
}

func startRegistry(t *testing.T) *testRegistry { return startWrapped(t, nil) }

// startWrapped is startRegistry with a wrapper around the handler.
func startWrapped(t *testing.T, wrap func(http.Handler) http.Handler) *testRegistry {
	t.Helper()
	now := time.Now()
	clusterCA, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	reg := registrytest.Start(t, clusterCA, false, wrap)
	r := &testRegistry{Registry: reg, clusterCA: clusterCA, clients: map[string]http.RoundTripper{"anyone": reg.Transport(t, nil)}}
	for _, role := range []pki.Role{pki.RoleAdmin, pki.RoleReader} {
		c, err := pki.IssueClient(clusterCA, "client-"+string(role), role, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		r.clients[string(role)] = reg.Transport(t, &c)
	}
	node, err := pki.IssueNode(reg.NodeIssuer, pki.NodeNames{CommonName: "n1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	r.clients["node"] = reg.Transport(t, &node)
	nodeAdmin, err := pki.IssueLeaf(reg.NodeIssuer, pki.Leaf{CommonName: "n2", Organization: []string{string(pki.RoleAdmin)}, Client: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	nodeAdmin.Certificate += reg.NodeIssuer.Certificate
	r.clients["node admin"] = reg.Transport(t, &nodeAdmin)
	return r
}

// ref returns the reference of path in the registry.
func (r *testRegistry) ref(t *testing.T, path string) name.Reference {
	t.Helper()
	ref, err := name.ParseReference(r.Host + "/" + path)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// status sends a request as the client who and returns the status of the answer.
func (r *testRegistry) status(t *testing.T, method, path, who string) int {
	t.Helper()
	return r.do(t, method, path, who, nil)
}

// do sends a request as the client who and returns the status of the answer. It decodes a JSON
// answer into out unless out is nil.
func (r *testRegistry) do(t *testing.T, method, path, who string, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, "https://"+r.Host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json")
	client := r.clients[who]
	switch who {
	case "e2e":
		client = r.clients["node"]
		req.SetBasicAuth("e2e", "s3cret")
	case "basic":
		client = r.clients["anyone"]
		req.SetBasicAuth("e2e", "s3cret")
	}
	resp, err := client.RoundTrip(req)
	if err != nil {
		t.Fatalf("%s %s as %s: %v", method, path, who, err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s as %s: %v", method, path, who, err)
		}
	}
	return resp.StatusCode
}

// TestRegistry proves who can use the registry. Node certificates and every client role can read,
// also with the Basic credentials containerd sends for a host's Registry. Only the admin can write
// and delete, not a reader, a node, or a certificate of the node issuer that claims the admin role.
// Without a certificate nothing is allowed, even with Basic credentials.
func TestRegistry(t *testing.T) {
	r := startRegistry(t)
	img, err := random.Image(1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref := r.ref(t, "docker.io/library/busybox:1.37.0")
	for _, who := range []string{"anyone", "reader", "node", "node admin"} {
		err := remote.Write(ref, img, remote.WithTransport(r.clients[who]))
		// Without a certificate, already the first read of the push is refused.
		if err == nil || !strings.Contains(err.Error(), "admin role") && !(who == "anyone" && strings.Contains(err.Error(), "401")) {
			t.Errorf("%s pushed, or was refused for another reason: %v", who, err)
		}
	}
	for who, want := range map[string]int{"anyone": http.StatusUnauthorized, "reader": http.StatusForbidden, "node": http.StatusForbidden, "node admin": http.StatusForbidden, "e2e": http.StatusForbidden, "basic": http.StatusUnauthorized} {
		if got := r.status(t, http.MethodPost, "/v2/docker.io/library/busybox/blobs/uploads/", who); got != want {
			t.Errorf("an upload as %s: %d, want %d", who, got, want)
		}
	}
	if err := remote.Write(ref, img, remote.WithTransport(r.clients["admin"])); err != nil {
		t.Fatalf("the admin's push: %v", err)
	}
	want, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	for _, auth := range []authn.Authenticator{authn.Anonymous, &authn.Basic{Username: "e2e", Password: "s3cret"}} {
		got, err := remote.Image(ref, remote.WithTransport(r.clients["node"]), remote.WithAuth(auth))
		if err != nil {
			t.Fatalf("a pull with %T: %v", auth, err)
		}
		if d, _ := got.Digest(); d != want {
			t.Errorf("a pull with %T: %s, want %s", auth, d, want)
		}
	}
	// Send the credentials with the first request, as containerd does once it has them.
	if got := r.status(t, http.MethodGet, "/v2/docker.io/library/busybox/manifests/1.37.0", "e2e"); got != http.StatusOK {
		t.Errorf("a read with Basic credentials: %d, want 200", got)
	}
	for _, who := range []string{"node", "reader", "admin"} {
		repos, err := remote.Catalog(context.Background(), ref.Context().Registry, remote.WithTransport(r.clients[who]))
		if err != nil || !slices.Equal(repos, []string{"docker.io/library/busybox"}) {
			t.Errorf("the catalog as %s: %v, %v", who, repos, err)
		}
	}
	for _, who := range []string{"anyone", "basic"} {
		for _, path := range []string{"/v2/", "/v2/_catalog", "/v2/docker.io/library/busybox/manifests/1.37.0", "/v2/docker.io/library/busybox/tags/list"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				if got := r.status(t, method, path, who); got != http.StatusUnauthorized {
					t.Errorf("%s %s as %s: %d, want 401", method, path, who, got)
				}
			}
		}
	}
	if _, err := remote.Image(ref, remote.WithTransport(r.clients["anyone"])); err == nil || !strings.Contains(err.Error(), "a node's or a client file's") {
		t.Errorf("a pull without a certificate: %v, want a refusal that names the certificate it needs", err)
	}
	if err := remote.Delete(ref, remote.WithTransport(r.clients["reader"])); err == nil {
		t.Error("a reader deleted")
	}
	if err := remote.Delete(ref, remote.WithTransport(r.clients["admin"])); err != nil {
		t.Fatalf("the admin's delete of the tag: %v", err)
	}
	if _, err := remote.Head(ref, remote.WithTransport(r.clients["reader"])); err == nil {
		t.Error("the deleted tag still resolves")
	}
	byDigest := r.ref(t, "docker.io/library/busybox@"+want.String())
	if _, err := remote.Head(byDigest, remote.WithTransport(r.clients["reader"])); err != nil {
		t.Errorf("the manifest of the deleted tag: %v", err)
	}
	if err := remote.Delete(byDigest, remote.WithTransport(r.clients["admin"])); err != nil {
		t.Errorf("the admin's delete by digest: %v", err)
	}
	if _, err := remote.Head(byDigest, remote.WithTransport(r.clients["reader"])); err == nil {
		t.Error("the deleted manifest still resolves")
	}
}

// TestRegistryRefusesRevoked proves that the registry refuses the same certificates as chalkd, by
// name. An admin client issued before its cutoff and a node with a retired name can neither push
// nor pull, while others can. The registry does not start with a list that no cluster CA signed.
func TestRegistryRefusesRevoked(t *testing.T) {
	now := time.Now()
	clusterCA, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pki.IssueClient(clusterCA, "alice", pki.RoleAdmin, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	// The cluster CA was made just now, so the certificate's issue time is the CA's. That is before
	// the cutoff.
	cutoff := time.Now()
	sign := func(ca pki.CertKey, version uint64, v any) *trustlists.SignedList {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := pki.SignList(ca, data)
		if err != nil {
			t.Fatal(err)
		}
		return &trustlists.SignedList{Version: version, List: data, Signature: sig}
	}
	trust := func(ca pki.CertKey) trustlists.File {
		return trustlists.File{
			Revocations: sign(ca, 2, trustlists.Revocations{Version: 2, Entries: []trustlists.Revocation{{Name: "alice", IssuedBefore: cutoff}}}),
			Retired:     sign(ca, 1, trustlists.Retired{Version: 1, Names: []string{"n1"}}),
		}
	}
	reg := registrytest.StartTrusting(t, clusterCA, trust(clusterCA))
	clients := map[string]http.RoundTripper{"alice": reg.Transport(t, &admin)}
	for _, name := range []string{"n1", "n2"} {
		node, err := pki.IssueNode(reg.NodeIssuer, pki.NodeNames{CommonName: name}, now)
		if err != nil {
			t.Fatal(err)
		}
		clients[name] = reg.Transport(t, &node)
	}
	bob, err := pki.IssueClient(clusterCA, "bob", pki.RoleAdmin, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	clients["bob"] = reg.Transport(t, &bob)

	img, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.ParseReference(reg.Host + "/docker.io/library/busybox:1.37.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img, remote.WithTransport(clients["alice"])); err == nil || !strings.Contains(err.Error(), "this one is revoked: issued ") {
		t.Errorf("alice's push: %v, want the refusal of her revoked certificate", err)
	}
	if err := remote.Write(ref, img, remote.WithTransport(clients["bob"])); err != nil {
		t.Fatalf("bob's push: %v", err)
	}
	for who, want := range map[string]string{"alice": "this one is revoked: issued ", "n1": "this one is revoked: n1 is retired (retired v1)", "n2": ""} {
		_, err := remote.Image(ref, remote.WithTransport(clients[who]))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s's pull: %v, want %q", who, err, want)
		}
	}

	other, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	node, err := pki.IssueNode(reg.NodeIssuer, pki.NodeNames{CommonName: "registry"}, now)
	if err != nil {
		t.Fatal(err)
	}
	c := registrytest.Files(t, t.TempDir(), clusterCA, reg.NodeIssuer, node, trust(other))
	if _, err := registry.New(context.Background(), c); err == nil || !strings.Contains(err.Error(), "the node's lists: revocations v2: the list's signature does not verify under any trusted cluster CA") {
		t.Errorf("a registry with lists of another cluster CA: %v", err)
	}
}

// TestCollect proves that a collection frees the blobs of a deleted image and keeps an untagged
// manifest that was never deleted. While it runs, writes and a second collection are refused. A
// push afterwards uploads the freed blobs again.
func TestCollect(t *testing.T) {
	r := startRegistry(t)
	admin, node := remote.WithTransport(r.clients["admin"]), remote.WithTransport(r.clients["node"])
	kept, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := random.Image(4096, 2)
	if err != nil {
		t.Fatal(err)
	}
	keptDigest, _ := kept.Digest()
	untagged := r.ref(t, "docker.io/library/kept@"+keptDigest.String())
	if err := remote.Write(untagged, kept, admin); err != nil {
		t.Fatal(err)
	}
	ref := r.ref(t, "docker.io/library/gone:1")
	if err := remote.Write(ref, gone, admin); err != nil {
		t.Fatal(err)
	}
	goneDigest, _ := gone.Digest()
	if err := remote.Delete(r.ref(t, "docker.io/library/gone@"+goneDigest.String()), admin); err != nil {
		t.Fatal(err)
	}
	freed, err := r.Collect(context.Background())
	if err != nil || freed < 4096*2 {
		t.Fatalf("Collect = %d, %v; want the deleted image's layers freed", freed, err)
	}
	if _, err := remote.Image(untagged, node); err != nil {
		t.Errorf("an untagged manifest is gone: %v", err)
	}
	if freed, err := r.Collect(context.Background()); err != nil || freed != 0 {
		t.Errorf("a collection with nothing to collect: %d, %v", freed, err)
	}
	// While a collection has the lock, writes are refused but reads work.
	release := r.HoldCollection()
	if got := r.status(t, http.MethodPost, "/v2/docker.io/library/gone/blobs/uploads/", "admin"); got != http.StatusServiceUnavailable {
		t.Errorf("a write during a collection: %d, want 503", got)
	}
	if _, err := remote.Image(untagged, node); err != nil {
		t.Errorf("a read during a collection: %v", err)
	}
	if _, err := r.Collect(context.Background()); !errors.Is(err, registry.ErrCollecting) {
		t.Errorf("a second collection: %v, want ErrCollecting", err)
	}
	release()
	if err := remote.Write(ref, gone, admin); err != nil {
		t.Fatalf("a push after the collection: %v", err)
	}
	pulled, err := remote.Image(ref, node)
	if err != nil {
		t.Fatalf("the image pushed again: %v", err)
	}
	layers, err := pulled.Layers()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		rc, err := l.Compressed()
		if err != nil {
			t.Fatalf("a layer of the image pushed again: %v", err)
		}
		rc.Close()
	}
}

// TestRegistryOnIPv6 proves that the registry works on ::1 with a node certificate for that
// address.
func TestRegistryOnIPv6(t *testing.T) {
	clusterCA, err := pki.NewClusterCA("lab", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reg := registrytest.Start(t, clusterCA, true, nil)
	if !strings.HasPrefix(reg.Host, "[::1]:") {
		t.Errorf("Host = %s, want [::1]:<port>", reg.Host)
	}
	registryName, err := name.NewRegistry(reg.Host)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := pki.IssueClient(clusterCA, "reader", pki.RoleReader, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if repos, err := remote.Catalog(context.Background(), registryName, remote.WithTransport(reg.Transport(t, &reader))); err != nil || len(repos) != 0 {
		t.Errorf("the catalog: %v, %v", repos, err)
	}
}

// TestCollectOverHTTP proves that only the admin can start a collection, that only one runs at a
// time, and that the answer has the bytes freed.
func TestCollectOverHTTP(t *testing.T) {
	r := startRegistry(t)
	for who, want := range map[string]int{"anyone": http.StatusUnauthorized, "reader": http.StatusForbidden, "node admin": http.StatusForbidden} {
		if got := r.status(t, http.MethodPost, registry.GCPath, who); got != want {
			t.Errorf("a collection as %s: %d, want %d", who, got, want)
		}
	}
	if got := r.status(t, http.MethodGet, registry.GCPath, "admin"); got != http.StatusMethodNotAllowed {
		t.Errorf("GET %s: %d, want 405", registry.GCPath, got)
	}
	release := r.HoldCollection()
	if got := r.status(t, http.MethodPost, registry.GCPath, "admin"); got != http.StatusConflict {
		t.Errorf("a collection during another: %d, want 409", got)
	}
	release()
	img, err := random.Image(2048, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r.ref(t, "ghcr.io/x/y:1"), img, remote.WithTransport(r.clients["admin"])); err != nil {
		t.Fatal(err)
	}
	// Collections keep untagged manifests, so delete the digest and not only the tag.
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Delete(r.ref(t, "ghcr.io/x/y@"+digest.String()), remote.WithTransport(r.clients["admin"])); err != nil {
		t.Fatal(err)
	}
	var res registry.GCResult
	if code := r.do(t, http.MethodPost, registry.GCPath, "admin", &res); code != http.StatusOK || res.FreedBytes < 2048 {
		t.Errorf("the admin's collection: %d, %+v", code, res)
	}
}

// TestLocal proves that the socket's handler, without a certificate, serves reads, deletes a
// manifest by its digest and collects garbage, but refuses uploads.
func TestLocal(t *testing.T) {
	r := startRegistry(t)
	img, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r.ref(t, "docker.io/library/local:1"), img, remote.WithTransport(r.clients["admin"])); err != nil {
		t.Fatal(err)
	}
	local := httptest.NewServer(r.Local())
	defer local.Close()
	resp, err := http.Get(local.URL + "/v2/_catalog")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "docker.io/library/local") {
		t.Errorf("the catalog over the socket: %d %s", resp.StatusCode, body)
	}
	resp, err = http.Post(local.URL+"/v2/docker.io/library/local/blobs/uploads/", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("an upload over the socket: %d, want 405", resp.StatusCode)
	}
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodDelete, local.URL+"/v2/docker.io/library/local/manifests/"+digest.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("a deletion over the socket: %d, want 202", resp.StatusCode)
	}
	resp, err = http.Post(local.URL+registry.GCPath, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var freed registry.GCResult
	err = json.NewDecoder(resp.Body).Decode(&freed)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || err != nil || freed.FreedBytes == 0 {
		t.Errorf("a collection over the socket: %d, %+v, %v", resp.StatusCode, freed, err)
	}
}
