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

// Timeouts of the registry hooks. A listing requests every tag of every repository, and a garbage
// collection walks the registry's storage.
const (
	registryTimeout = time.Minute
	collectTimeout  = 10 * time.Minute
)

// ReasonBadImage means that the image given to registry-delete has neither a tag nor a digest.
const ReasonBadImage = "BAD_IMAGE"

// registryRetry is how long a hook waits before it asks a registry that did not answer again.
const registryRetry = 5 * time.Second

// notServing is the registry hooks' message on a node that serves no cluster registry.
const notServing = "serves no cluster registry"

// RegistryCatalog is the answer of registry-catalog: the tagged images of the cluster registry on
// this node.
type RegistryCatalog struct {
	Images []RegistryImage `json:"images"`
}

// RegistryImage is one tag of a repository with the digest of its manifest.
type RegistryImage struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// RegistryDeleteArgs are the arguments of registry-delete. The image is <repository>:<tag> or
// <repository>@<digest>, with the repository's path in the registry.
type RegistryDeleteArgs struct {
	Image string `json:"image"`
}

// manifestTypes are the media types the hooks accept for a manifest.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// registryClient returns a private client, or nil on a node that serves no registry. The registry
// unit's environment file decides that and not the socket, because systemd removes the socket
// whenever the registry stops. While it is stopped, the client's requests fail.
// The caller closes idle connections when the hook finishes.
func (h *Hooks) registryClient() (*http.Client, error) {
	if _, err := os.Stat(h.o.RegistryEnv); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(ctx, "unix", h.o.RegistrySocket)
	}}}, nil
}

// registryDo sends a request for a manifest to the registry over c and returns the answer, which
// the caller closes. If the status is not one of ok, it returns an error with the registry's
// message.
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

// registryCatalog lists the tagged images of the cluster registry on this node with their digests.
// The list is empty on a node that serves none.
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

// resolve returns the digest of the manifest that ref, a tag or a digest, refers to in repo. It
// returns "" if the registry does not have it.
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

// splitImage splits <repository>:<tag> or <repository>@<digest> into the repository and the tag or
// digest. If the image has both, it returns the digest.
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

// registryDelete deletes an image's manifest, and with it every tag of that manifest, from the
// cluster registry on this node. The blobs stay until the next garbage collection. It does nothing
// if the registry does not have the image or the node serves none.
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

// registryCollect collects the garbage of the cluster registry on this node: the blobs no manifest
// references any more.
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
