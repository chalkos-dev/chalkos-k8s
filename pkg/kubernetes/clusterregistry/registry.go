// The comments // --8<-- mark the section the docs include.

// Package clusterregistry is the Kubernetes flavor's cluster registry. It reads the ClusterRegistry
// kind and provides the endpoints from which containerd pulls the images of the mirrored hosts.
package clusterregistry

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/chalkos-dev/chalkos/pkg/pki"
)

const (
	// Kind is the kind ClusterRegistry in k8s.chalkos.dev/v1alpha1.
	Kind = "ClusterRegistry"
	// DefaultPort is the default port in the kind's schema.
	DefaultPort = 5000
	// Socket is the registry's socket on a node that serves it. Members of its group can read,
	// delete manifests and collect garbage through it.
	Socket = "/run/k8s-registry/registry.sock"
	// EnvFile is the environment file of the registry's unit, in the output k8s-registry. Only a
	// node that serves the registry has it, and it stays there while the registry is stopped.
	EnvFile = "/run/chalkos/outputs/k8s-registry/registry.env"
	// GCPath is the path to POST to for collecting the registry's garbage.
	GCPath = "/chalkos/v1/gc"
)

// GCResult is the answer to a garbage collection: how many bytes it freed.
type GCResult struct {
	FreedBytes int64 `json:"freedBytes"`
}

// Spec is a ClusterRegistry's spec as written.
type Spec struct {
	Mirrors   []string `json:"mirrors"`
	Endpoints []string `json:"endpoints"`
	Port      int      `json:"port"`
	ReaderCAs []string `json:"readerCAs"`
}

// Registry is a parsed ClusterRegistry: the prefixes of the hosts it mirrors, its endpoints in pull
// order, its port, and the CAs of other clusters whose certificates may read from it.
type Registry struct {
	// Mirrors are the prefixes of the mirrored hosts, as returned by Prefix.
	Mirrors   []string
	Endpoints []netip.Addr
	Port      int
	// ReaderCAs is one PEM bundle of the reader CAs without duplicates, or "" for none.
	ReaderCAs string
}

// repoComponent matches a component of a repository path as defined by the OCI distribution spec.
var repoComponent = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)

// Prefix returns the path below which the cluster registry keeps the images of host. containerd
// also looks up the host's hosts.toml in a directory of this name. It is host in lower case, and
// docker.io for Docker Hub. A host that cannot start a repository path, such as one with a port, is
// refused.
func Prefix(host string) (string, error) {
	p := strings.ToLower(host)
	if p == "index.docker.io" {
		p = "docker.io"
	}
	if !repoComponent.MatchString(p) {
		return "", fmt.Errorf("%q cannot start a repository path; name a registry host without a port", host)
	}
	return p, nil
}

// New reads a ClusterRegistry's spec.
func New(s Spec) (Registry, error) {
	if len(s.Mirrors) == 0 {
		return Registry{}, errors.New("mirrors: none; name the registry hosts the cluster registry serves")
	}
	if len(s.Endpoints) == 0 {
		return Registry{}, errors.New("endpoints: none; name the addresses of the nodes that serve the cluster registry")
	}
	r := Registry{Port: cmp.Or(s.Port, DefaultPort)}
	if r.Port < 1024 || r.Port > 65535 {
		return Registry{}, fmt.Errorf("port: %d is no TCP port from 1024 to 65535, which chalkos-k8s-registry serves on without privileges", r.Port)
	}
	named := map[string]string{}
	for _, m := range s.Mirrors {
		p, err := Prefix(m)
		if err != nil {
			return Registry{}, fmt.Errorf("mirrors: %w", err)
		}
		if other, ok := named[p]; ok {
			return Registry{}, fmt.Errorf("mirrors: %s and %s name the same registry %s; name each host once", other, m, p)
		}
		named[p] = m
		r.Mirrors = append(r.Mirrors, p)
	}
	written := map[netip.Addr]string{}
	for _, e := range s.Endpoints {
		a, err := netip.ParseAddr(e)
		if err != nil || a.Zone() != "" {
			return Registry{}, fmt.Errorf("endpoints: %q is no IP address without a zone", e)
		}
		a = a.Unmap()
		if other, ok := written[a]; ok {
			return Registry{}, fmt.Errorf("endpoints: %s and %s are the same address; name each address once", other, e)
		}
		written[a] = e
		r.Endpoints = append(r.Endpoints, a)
	}
	for i, p := range s.ReaderCAs {
		certs, err := pki.ParseBundle(p)
		if err != nil {
			return Registry{}, fmt.Errorf("readerCAs[%d]: %w", i, err)
		}
		for _, c := range certs {
			if !c.IsCA || !c.BasicConstraintsValid {
				return Registry{}, fmt.Errorf("readerCAs[%d]: the certificate %s is no CA", i, c.Subject)
			}
		}
	}
	r.ReaderCAs = pki.Bundle(s.ReaderCAs...)
	return r, nil
}

// Addrs parses a node's static addresses from its identity. IPv4-mapped ones are converted to IPv4,
// and unreadable ones are left out.
func Addrs(static []string) []netip.Addr {
	var out []netip.Addr
	for _, s := range static {
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// Serving returns the first endpoint that is one of the node's static addresses. ok is false on a
// node that does not serve the cluster registry.
func (r Registry) Serving(static []netip.Addr) (endpoint netip.Addr, ok bool) {
	for _, e := range r.Endpoints {
		if slices.Contains(static, e) {
			return e, true
		}
	}
	return netip.Addr{}, false
}

// --8<-- [start:ordered]

// Ordered returns the endpoints in the order in which a node with the static addresses pulls from
// them: the one it serves itself first, then the others in their given order.
func (r Registry) Ordered(static []netip.Addr) []netip.Addr {
	own, ok := r.Serving(static)
	if !ok {
		return r.Endpoints
	}
	out := []netip.Addr{own}
	for _, e := range r.Endpoints {
		if e != own {
			out = append(out, e)
		}
	}
	return out
}

// --8<-- [end:ordered]

// Host returns an endpoint's host and port for URLs and image references, with an IPv6 address in
// brackets.
func (r Registry) Host(e netip.Addr) string {
	return netip.AddrPortFrom(e, uint16(r.Port)).String()
}

// Env returns the environment file of the unit that serves the registry. It sets the port.
func (r Registry) Env() string {
	return fmt.Sprintf("PORT=%d\n", r.Port)
}

// Firewall returns the nftables table that opens port, on a node whose NixOS firewall accepts
// packets with mark. The input chain runs before the firewall's. It clears the mark and sets it
// only on TCP to port. The clear chain runs after the firewall's, so the mark does not remain on
// the packet.
func Firewall(port int, mark string) string {
	clear := fmt.Sprintf("meta mark & %s == %s meta mark set meta mark ^ %s", mark, mark, mark)
	return fmt.Sprintf(`table inet k8s-registry
delete table inet k8s-registry
table inet k8s-registry {
  chain input {
    type filter hook input priority filter - 1; policy accept;
    %s
    tcp dport %d meta mark set meta mark | %s
  }
  chain clear {
    type filter hook input priority filter + 1; policy accept;
    %s
  }
}
`, clear, port, mark, clear)
}

// MirrorURLs returns, by prefix, the URLs of each mirrored host's copy in the cluster registry.
// They have the form https://<endpoint>/v2/<prefix>, the root of the registry API below which the
// host's repositories are. They are in the order in which a node with the static addresses pulls
// from them.
func (r Registry) MirrorURLs(static []netip.Addr) map[string][]string {
	out := map[string][]string{}
	ordered := r.Ordered(static)
	for _, p := range r.Mirrors {
		for _, e := range ordered {
			out[p] = append(out[p], "https://"+r.Host(e)+"/v2/"+p)
		}
	}
	return out
}
