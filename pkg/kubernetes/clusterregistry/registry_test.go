package clusterregistry

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// TestNew checks that the mirrored hosts are lower-cased, Docker Hub becomes docker.io, the
// endpoints are parsed as addresses and the port defaults to 5000.
func TestNew(t *testing.T) {
	r, err := New(Spec{Mirrors: []string{"Docker.io", "index.docker.io.example", "ghcr.io"}, Endpoints: []string{"fd00::11", "192.0.2.12"}})
	if err != nil {
		t.Fatal(err)
	}
	want := Registry{
		Mirrors:   []string{"docker.io", "index.docker.io.example", "ghcr.io"},
		Endpoints: []netip.Addr{netip.MustParseAddr("fd00::11"), netip.MustParseAddr("192.0.2.12")},
		Port:      DefaultPort,
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("New = %+v, want %+v", r, want)
	}
	if r, err := New(Spec{Mirrors: []string{"index.docker.io"}, Endpoints: []string{"::ffff:192.0.2.1"}, Port: 5001}); err != nil || r.Mirrors[0] != "docker.io" || r.Endpoints[0] != netip.MustParseAddr("192.0.2.1") || r.Port != 5001 {
		t.Errorf("New = %+v, %v", r, err)
	}
}

// TestNewRefuses checks values that the kind's schema accepts but that are not valid in a
// repository path or as an address, and duplicates in a different spelling.
func TestNewRefuses(t *testing.T) {
	for _, tc := range []struct {
		spec Spec
		want string
	}{
		{Spec{Endpoints: []string{"fd00::11"}}, "mirrors: none"},
		{Spec{Mirrors: []string{"docker.io"}}, "endpoints: none"},
		{Spec{Mirrors: []string{"a.-b"}, Endpoints: []string{"fd00::11"}}, `"a.-b" cannot start a repository path`},
		{Spec{Mirrors: []string{"docker.io", "index.docker.io"}, Endpoints: []string{"fd00::11"}}, "docker.io and index.docker.io name the same registry docker.io"},
		{Spec{Mirrors: []string{"docker.io"}, Endpoints: []string{"fe80::1%eth0"}}, `"fe80::1%eth0" is no IP address without a zone`},
		{Spec{Mirrors: []string{"docker.io"}, Endpoints: []string{"fd00::11", "fd00:0::11"}}, "fd00::11 and fd00:0::11 are the same address"},
		{Spec{Mirrors: []string{"docker.io"}, Endpoints: []string{"fd00::11"}, Port: 70000}, "port: 70000 is no TCP port"},
		{Spec{Mirrors: []string{"docker.io"}, Endpoints: []string{"fd00::11"}, Port: 443}, "port: 443 is no TCP port from 1024"},
		{Spec{Mirrors: []string{"a..b"}, Endpoints: []string{"fd00::11"}}, `"a..b" cannot start a repository path`},
		{Spec{Mirrors: []string{"foo-.bar"}, Endpoints: []string{"fd00::11"}}, `"foo-.bar" cannot start a repository path`},
	} {
		if _, err := New(tc.spec); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("New(%+v) = %v, want %q", tc.spec, err, tc.want)
		}
	}
}

// TestMirrorURLs checks that the node's own endpoint comes first, that the URLs are below the
// registry API's root, and that an IPv6 endpoint is in brackets.
func TestMirrorURLs(t *testing.T) {
	r, err := New(Spec{Mirrors: []string{"docker.io", "ghcr.io"}, Endpoints: []string{"fd00::11", "192.0.2.12", "fd00::13"}})
	if err != nil {
		t.Fatal(err)
	}
	own := Addrs([]string{"10.0.0.1", "192.0.2.12", "not an address"})
	if e, ok := r.Serving(own); !ok || e != netip.MustParseAddr("192.0.2.12") {
		t.Errorf("Serving = %v, %v", e, ok)
	}
	if _, ok := r.Serving(Addrs([]string{"10.0.0.1"})); ok {
		t.Error("a node of none of the endpoints serves")
	}
	want := map[string][]string{
		"docker.io": {"https://192.0.2.12:5000/v2/docker.io", "https://[fd00::11]:5000/v2/docker.io", "https://[fd00::13]:5000/v2/docker.io"},
		"ghcr.io":   {"https://192.0.2.12:5000/v2/ghcr.io", "https://[fd00::11]:5000/v2/ghcr.io", "https://[fd00::13]:5000/v2/ghcr.io"},
	}
	if got := r.MirrorURLs(own); !reflect.DeepEqual(got, want) {
		t.Errorf("MirrorURLs = %v, want %v", got, want)
	}
	if got := r.MirrorURLs(nil)["ghcr.io"][0]; got != "https://[fd00::11]:5000/v2/ghcr.io" {
		t.Errorf("a node that serves none starts at %s", got)
	}
}

// TestUnitFiles checks the unit's port and the firewall table. The table marks only TCP to that
// port, and clears the mark before and after the firewall's chain.
func TestUnitFiles(t *testing.T) {
	if got := (Registry{Port: 5001}).Env(); got != "PORT=5001\n" {
		t.Errorf("Env = %q", got)
	}
	want := `table inet k8s-registry
delete table inet k8s-registry
table inet k8s-registry {
  chain input {
    type filter hook input priority filter - 1; policy accept;
    meta mark & 0x04000000 == 0x04000000 meta mark set meta mark ^ 0x04000000
    tcp dport 5001 meta mark set meta mark | 0x04000000
  }
  chain clear {
    type filter hook input priority filter + 1; policy accept;
    meta mark & 0x04000000 == 0x04000000 meta mark set meta mark ^ 0x04000000
  }
}
`
	if got := Firewall(5001, "0x04000000"); got != want {
		t.Errorf("Firewall = %s, want %s", got, want)
	}
}

// TestNewReaderCAs checks that the reader CAs are joined into one bundle. An entry that is not a
// PEM certificate, or has a certificate that is not a CA, is refused.
func TestNewReaderCAs(t *testing.T) {
	now := time.Now()
	edge, err := pki.NewClusterCA("edge", now)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pki.NewClusterCA("other", now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := pki.IssueClient(edge, "w1", pki.RoleReader, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	base := Spec{Mirrors: []string{"ghcr.io"}, Endpoints: []string{"fd00::11"}}
	spec := base
	spec.ReaderCAs = []string{edge.Certificate + "\n\n", other.Certificate}
	r, err := New(spec)
	if want := edge.Certificate + other.Certificate; err != nil || r.ReaderCAs != want {
		t.Fatalf("New = %q, %v; want %q", r.ReaderCAs, err, want)
	}
	if r, err := New(base); err != nil || r.ReaderCAs != "" {
		t.Errorf("New without reader CAs = %q, %v", r.ReaderCAs, err)
	}
	for name, tc := range map[string]struct{ pem, want string }{
		"no PEM": {"edge", "readerCAs[1]: the bundle holds data that is not PEM"},
		"no CA":  {leaf.Certificate, "readerCAs[1]: the certificate CN=w1"},
	} {
		spec := base
		spec.ReaderCAs = []string{edge.Certificate, tc.pem}
		if _, err := New(spec); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
