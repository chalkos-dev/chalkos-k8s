// Package credprovider is the kubelet's image credential provider on chalkos. chalkos-k8s
// registry-credentials writes the provider's config and the node's registry credentials from its
// Registry documents. For an image of a host with credentials, the kubelet runs chalkos-k8s
// credential-provider, which returns them. The kubelet passes them to containerd with the pull,
// like those of an imagePullSecret.
package credprovider

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
	"github.com/chalkos-dev/chalkos/pkg/imageref"
	"github.com/chalkos-dev/chalkos/pkg/jsonfile"
)

const apiVersion = "credentialprovider.kubelet.k8s.io/v1"

// cacheDuration is how long the kubelet reuses an answer for a registry. chalkos restarts the
// kubelet when a Registry or its password changes, which empties the cache. The duration therefore
// only limits how long an outdated answer is used if that restart did not happen. With five
// minutes, chalkos-k8s runs at most once in that time for each registry with credentials.
const cacheDuration = "5m"

// Login is a registry's user and password from a Registry document. An empty Username means an
// anonymous registry.
type Login struct {
	Host, Username, Password string
}

// auth is a registry's credentials in credentials.json and the kubelet's response.
type auth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// providerConfig is the kubelet's CredentialProviderConfig.
type providerConfig struct {
	APIVersion string     `json:"apiVersion"`
	Kind       string     `json:"kind"`
	Providers  []provider `json:"providers"`
}

type provider struct {
	Name                 string   `json:"name"`
	MatchImages          []string `json:"matchImages"`
	DefaultCacheDuration string   `json:"defaultCacheDuration"`
	APIVersion           string   `json:"apiVersion"`
	Args                 []string `json:"args"`
}

// request is the kubelet's CredentialProviderRequest.
type request struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Image      string `json:"image"`
}

// response is the CredentialProviderResponse the kubelet reads.
type response struct {
	APIVersion   string          `json:"apiVersion"`
	Kind         string          `json:"kind"`
	CacheKeyType string          `json:"cacheKeyType"`
	Auth         map[string]auth `json:"auth,omitempty"`
}

// kubeletHost returns the registry host in the form the kubelet uses. It is that of RegistryHost,
// except docker.io for Docker Hub, because the kubelet normalises image names.
func kubeletHost(host string) (string, error) {
	reg, err := imageref.RegistryHost(host)
	if reg == imageref.DockerHub {
		reg = "docker.io"
	}
	return reg, err
}

// Write writes the provider config, credentials.json and the kubelet's flags file into dir. Only
// root can read dir and credentials.json. The kubelet reads the config when it starts.
//
// The config runs chalkos-k8s credential-provider from bin for each host of a login with a user.
// credentials.json has only the users and passwords of the current logins. Without a login with a
// user the flags stay empty, because the kubelet refuses a config without providers.
//
// An IPv6 host needs a port. The kubelet strips the brackets of an IPv6 address only together with
// a port, and would otherwise read them as a character class in its glob.
func Write(dir, bin string, logins []Login) error {
	creds := map[string]auth{}
	for _, l := range logins {
		if l.Username == "" {
			continue
		}
		h, err := kubeletHost(l.Host)
		if err != nil {
			return fmt.Errorf("registry %q: %w", l.Host, err)
		}
		if strings.HasPrefix(h, "[") && !strings.Contains(h, "]:") {
			return fmt.Errorf("registry %q: the kubelet matches an IPv6 host only with its port; give the port, such as %s:443", l.Host, h)
		}
		creds[h] = auth{l.Username, l.Password}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	cfgPath := filepath.Join(dir, "config.json")
	flags := "KUBELET_CREDENTIAL_PROVIDER_ARGS=\n"
	if len(creds) > 0 {
		flags = fmt.Sprintf("KUBELET_CREDENTIAL_PROVIDER_ARGS=--image-credential-provider-config=%s --image-credential-provider-bin-dir=%s\n", cfgPath, bin)
	}
	// The kubelet's config declares a list, so write [] and not null.
	matches := append([]string{}, slices.Sorted(maps.Keys(creds))...)
	cfg, err := json.Marshal(providerConfig{
		APIVersion: "kubelet.config.k8s.io/v1",
		Kind:       "CredentialProviderConfig",
		Providers: []provider{{
			Name: "chalkos-k8s", MatchImages: matches, DefaultCacheDuration: cacheDuration,
			APIVersion: apiVersion, Args: []string{"credential-provider"},
		}},
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(filepath.Join(dir, "credentials.json"), data, 0o600); err != nil {
		return err
	}
	if err := atomicfile.WriteFile(cfgPath, cfg, 0o644); err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(dir, "flags"), []byte(flags), 0o644)
}

// Provide reads the kubelet's CredentialProviderRequest from in and writes the answer to out: the
// credentials in dir for the registry of the image, matched by host and port. The answer has no
// credentials for a registry without any, for an image it cannot parse, and before Write wrote any.
// The pull then goes on without credentials.
func Provide(dir string, in io.Reader, out io.Writer) error {
	var req request
	if err := json.NewDecoder(in).Decode(&req); err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	if req.APIVersion != apiVersion || req.Kind != "CredentialProviderRequest" {
		return fmt.Errorf("the request is a %s %s, not a %s CredentialProviderRequest", req.APIVersion, req.Kind, apiVersion)
	}
	resp := response{APIVersion: apiVersion, Kind: "CredentialProviderResponse", CacheKeyType: "Registry"}
	creds, err := readCredentials(dir)
	if err != nil {
		return err
	}
	if ref, err := name.ParseReference(req.Image); err == nil {
		if host, err := kubeletHost(ref.Context().RegistryStr()); err == nil {
			if l, ok := creds[host]; ok {
				resp.Auth = map[string]auth{host: l}
			}
		}
	}
	return json.NewEncoder(out).Encode(resp)
}

// readCredentials returns the credentials that Write wrote into dir, by registry. There are none
// before the first Write.
func readCredentials(dir string) (map[string]auth, error) {
	var creds map[string]auth
	return creds, jsonfile.Read(filepath.Join(dir, "credentials.json"), &creds)
}
