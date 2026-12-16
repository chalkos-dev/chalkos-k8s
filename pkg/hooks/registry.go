package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/hook"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/clusterregistry"
)

// The budgets of the registry hooks: a listing asks for every tag of every repository; a
// collection walks the registry's storage.
const (
	registryTimeout = time.Minute
	collectTimeout  = 10 * time.Minute
)

// ReasonBadImage: registry-delete's image names neither a tag nor a digest.
const ReasonBadImage = "BAD_IMAGE"

// registryRetry is how long a registry hook waits before it asks again a registry that does not
// answer.
const registryRetry = 5 * time.Second

// notServing is the message of a registry hook on a node that serves no cluster registry.
const notServing = "serves no cluster registry"

// RegistryCatalog are the facts of registry-catalog: the tagged images of the cluster registry the
// node serves.
type RegistryCatalog struct {
	Images []RegistryImage `json:"images"`
}

// RegistryImage is a tag of a repository of the cluster registry and the digest of its manifest.
type RegistryImage struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// RegistryDeleteArgs are the arguments of registry-delete: the image, as
// <repository>:<tag> or <repository>@<digest>, its repository below the registry's root.
type RegistryDeleteArgs struct {
	Image string `json:"image"`
}

// manifestTypes are the media types a manifest is read as.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// registryClient returns a private client, or nil on a node that serves no registry.
// The caller closes idle connections when the hook finishes.
func (h *Hooks) registryClient() (*http.Client, error) {
	if _, err := os.Stat(h.o.RegistrySocket); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(ctx, "unix", h.o.RegistrySocket)
	}}}, nil
}

// registryDo sends a request to the registry over c, with the Accept header of a manifest, and
// returns its answer, which the caller closes; one of another status than the ones ok names
// fails, with the registry's message.
func registryDo(ctx context.Context, c *http.Client, method, path string, ok ...int) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://registry"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestTypes)
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the registry does not answer: %w", err)
	}
	if slices.Contains(ok, resp.StatusCode) {
		return resp, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return nil, fmt.Errorf("%s %s: the registry answers %s: %s", method, path, resp.Status, strings.TrimSpace(string(body)))
}

// registryCatalog lists the tagged images of the cluster registry the node serves, each tag with
// its manifest's digest; a node that serves none lists none.
func (h *Hooks) registryCatalog(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[RegistryCatalog] {
	cat := RegistryCatalog{Images: []RegistryImage{}}
	c, err := h.registryClient()
	if err != nil {
		return hook.Retry[RegistryCatalog](registryRetry, "%v", err)
	}
	if c == nil {
		return hook.OK(cat, notServing)
	}
	defer c.CloseIdleConnections()
	cat.Images, err = catalogImages(ctx, c)
	if errors.Is(err, errCatalogLimit) {
		return hook.Denied[RegistryCatalog](ReasonCatalogLimit, "%v", err)
	}
	if err != nil {
		return hook.Retry[RegistryCatalog](registryRetry, "%v", err)
	}
	return hook.OK(cat, "images: %d", len(cat.Images))
}

// resolve returns the digest of the manifest of repo the reference names, a tag or a digest; ""
// when the registry holds none.
func resolve(ctx context.Context, c *http.Client, repo, ref string) (string, error) {
	resp, err := registryDo(ctx, c, http.MethodHead, "/v2/"+repo+"/manifests/"+ref, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	return resp.Header.Get("Docker-Content-Digest"), nil
}

// splitImage splits an image, <repository>:<tag> or <repository>@<digest>, into its repository and
// its reference, the digest when it names one.
func splitImage(image string) (repo, ref string, err error) {
	if repo, digest, ok := strings.Cut(image, "@"); ok {
		repo, _, _ = strings.Cut(repo, ":")
		return repo, digest, nil
	}
	i := strings.LastIndex(image, ":")
	if i < 0 || strings.Contains(image[i:], "/") {
		return "", "", fmt.Errorf("%q names neither a tag nor a digest; write <repository>:<tag> or <repository>@<digest>", image)
	}
	return image[:i], image[i+1:], nil
}

// registryDelete deletes the manifest the image names from the cluster registry the node serves,
// with every tag of it; its blobs stay until a collection. An image the registry does not hold,
// and a node that serves none, delete nothing.
func (h *Hooks) registryDelete(ctx context.Context, _ hook.Call, a RegistryDeleteArgs) hook.Result[hook.None] {
	repo, ref, err := splitImage(a.Image)
	if err != nil {
		return hook.Denied[hook.None](ReasonBadImage, "%v", err)
	}
	c, err := h.registryClient()
	if err != nil {
		return hook.Retry[hook.None](registryRetry, "%v", err)
	}
	if c == nil {
		return hook.OK(hook.None{}, notServing)
	}
	defer c.CloseIdleConnections()
	digest, err := resolve(ctx, c, repo, ref)
	if err != nil {
		return hook.Retry[hook.None](registryRetry, "%v", err)
	}
	if digest == "" {
		return hook.OK(hook.None{}, "holds no %s", a.Image)
	}
	resp, err := registryDo(ctx, c, http.MethodDelete, "/v2/"+repo+"/manifests/"+digest, http.StatusAccepted, http.StatusNotFound)
	if err != nil {
		return hook.Retry[hook.None](registryRetry, "%v", err)
	}
	resp.Body.Close()
	return hook.OK(hook.None{}, "deleted %s@%s and its tags", repo, digest)
}

// registryCollect collects the garbage of the cluster registry the node serves: the blobs no
// manifest references any more.
func (h *Hooks) registryCollect(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[clusterregistry.GCResult] {
	c, err := h.registryClient()
	if err != nil {
		return hook.Retry[clusterregistry.GCResult](registryRetry, "%v", err)
	}
	if c == nil {
		return hook.OK(clusterregistry.GCResult{}, notServing)
	}
	defer c.CloseIdleConnections()
	resp, err := registryDo(ctx, c, http.MethodPost, clusterregistry.GCPath, http.StatusOK)
	if err != nil {
		return hook.Retry[clusterregistry.GCResult](registryRetry, "%v", err)
	}
	defer resp.Body.Close()
	var r clusterregistry.GCResult
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return hook.Retry[clusterregistry.GCResult](registryRetry, "the collection's answer: %v", err)
	}
	return hook.OK(r, "freed %d bytes", r.FreedBytes)
}
