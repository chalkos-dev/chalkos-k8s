package e2e

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"
)

// startRegistry serves the images listed in CHALKLAB_K8S_IMAGES from memory and returns its address
// on the host. Each image has its repository without the registry's host, as containerd asks a
// mirror for it, and the digest of the upstream manifest, which pinned references contain.
func startRegistry(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("CHALKLAB_K8S_IMAGES"))
	if err != nil {
		t.Fatal(err)
	}
	var images map[string]string
	if err := json.Unmarshal(data, &images); err != nil {
		t.Fatal(err)
	}
	host := ocitest.RegistryWith(t, nil)
	for ref, dir := range images {
		tagged, digest, _ := strings.Cut(ref, "@")
		tag, err := name.NewTag(tagged)
		if err != nil {
			t.Fatal(err)
		}
		pushLayout(t, dir, host+"/"+tag.RepositoryStr()+":"+tag.TagStr(), digest)
	}
	return host
}

// pushLayout pushes the only image of the OCI layout dir to ref with the original bytes of its
// manifest. If digest is not empty, the test fails unless the image has that digest.
func pushLayout(t *testing.T, dir, ref, digest string) {
	t.Helper()
	index, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	if len(manifest.Manifests) != 1 {
		t.Fatalf("%s holds %d images, want one", dir, len(manifest.Manifests))
	}
	img, err := index.Image(manifest.Manifests[0].Digest)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	dst, err := name.NewTag(ref, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(dst, img); err != nil {
		t.Fatalf("push %s: %v", ref, err)
	}
	got, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if digest != "" && got.String() != digest {
		t.Fatalf("%s pushed as %s, but its pinned reference names %s", dir, got, digest)
	}
}
