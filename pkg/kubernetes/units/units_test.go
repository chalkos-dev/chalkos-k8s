package units

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/config/slot"
	"github.com/chalkos-dev/chalkos/pkg/nodetrust"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/tool/tooltest"
)

// runtimeDocs writes the YAML documents below a new run directory, in the same form as chalkd.
func runtimeDocs(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	docs, err := config.Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if err := slot.WriteRuntime(dir, docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	return dir
}

// tree returns the contents of each file below dir, by its path relative to dir.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

const mirrors = `apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: lan}
spec: {host: "10.0.0.5:5000", insecure: true}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: hub}
spec: {registry: docker.io, endpoints: ["http://10.0.0.5:5000"]}
`

// registry-mirrors writes each registry's hosts.toml to its own directory and replaces the files of
// an earlier run. No temporary files stay next to the directory.
func TestRegistryMirrors(t *testing.T) {
	runDir := runtimeDocs(t, mirrors)
	parent := filepath.Join(t.TempDir(), "containerd")
	certs := filepath.Join(parent, "certs.d")
	write(t, filepath.Join(certs, "stale", "hosts.toml"), "server = \"https://stale.example\"\n")
	if err := RegistryMirrors(runDir, certs, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"10.0.0.5:5000/hosts.toml": "server = \"http://10.0.0.5:5000\"\n",
		"docker.io/hosts.toml":     "server = \"https://registry-1.docker.io\"\n\n[host.\"http://10.0.0.5:5000\"]\n  capabilities = [\"pull\", \"resolve\"]\n",
	}
	if got := tree(t, certs); !maps.Equal(got, want) {
		t.Errorf("certs.d = %q, want %q", got, want)
	}
	if info, err := os.Stat(certs); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("certs.d: %v, %v", info, err)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 1 {
		t.Errorf("left next to certs.d: %v", entries)
	}
}

// TestRegistryMirrorsPrivateCA proves that a Registry's ca applies to pulls from that registry's
// server, with and without a Mirror, and not to the mirror's endpoints.
func TestRegistryMirrorsPrivateCA(t *testing.T) {
	ca, err := pki.NewCA("test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	docs := fmt.Sprintf(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: private}
spec: {host: "10.0.0.5:5000", ca: %q}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: hub}
spec: {host: index.docker.io, ca: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: hub}
spec: {registry: docker.io, endpoints: ["https://mirror.example"]}
`, ca.Certificate)
	certs := filepath.Join(t.TempDir(), "certs.d")
	if err := RegistryMirrors(runtimeDocs(t, docs), certs, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	got := tree(t, certs)
	if got["10.0.0.5:5000/ca.crt"] != ca.Certificate || got["10.0.0.5:5000/hosts.toml"] != "ca = \"ca.crt\"\nserver = \"https://10.0.0.5:5000\"\n" {
		t.Error("missing or changed private registry CA")
	}
	if !strings.HasPrefix(got["docker.io/hosts.toml"], "ca = \"/run/chalkos/node/cluster-ca.pem\"\nserver = ") {
		t.Error("cluster CA must apply to the registry server, not its mirror")
	}
}

// A Mirror endpoint is verified with the ca of the Registry for the endpoint's own host. The
// endpoints stay in the Mirror's order.
func TestRegistryMirrorsEndpointCA(t *testing.T) {
	ca, err := pki.NewCA("test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	docs := fmt.Sprintf(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: private}
spec: {host: "10.0.0.5:5000", ca: %q}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: nodes}
spec: {host: nodes.example, ca: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: hub}
spec:
  registry: index.docker.io
  endpoints: ["https://public.example", "https://10.0.0.5:5000/v2/docker.io", "https://nodes.example"]
`, ca.Certificate)
	certs := filepath.Join(t.TempDir(), "certs.d")
	if err := RegistryMirrors(runtimeDocs(t, docs), certs, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	const endpoint = "\n[host.%q]\n  capabilities = [\"pull\", \"resolve\"]\n"
	want := "server = \"https://registry-1.docker.io\"\n" +
		fmt.Sprintf(endpoint, "https://public.example") +
		fmt.Sprintf(endpoint+"  override_path = true\n  ca = %q\n", "https://10.0.0.5:5000/v2/docker.io", filepath.Join(certs, "10.0.0.5:5000", "ca.crt")) +
		fmt.Sprintf(endpoint+"  ca = \"/run/chalkos/node/cluster-ca.pem\"\n", "https://nodes.example")
	got := tree(t, certs)
	if got["docker.io/hosts.toml"] != want {
		t.Errorf("docker.io/hosts.toml = %q, want %q", got["docker.io/hosts.toml"], want)
	}
	if got["10.0.0.5:5000/ca.crt"] != ca.Certificate {
		t.Errorf("10.0.0.5:5000/ca.crt = %q, want the Registry's ca", got["10.0.0.5:5000/ca.crt"])
	}
}

// If a document cannot be read, the files do not change and no temporary files stay next to them.
func TestRegistryMirrorsKeepsTheFilesOnAFailure(t *testing.T) {
	runDir := runtimeDocs(t, mirrors)
	root, err := filepath.EvalSymlinks(filepath.Join(runDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "oci.chalkos.dev", "Mirror", "hub.json"), "{")
	parent := t.TempDir()
	certs := filepath.Join(parent, "certs.d")
	write(t, filepath.Join(certs, "docker.io", "hosts.toml"), "old\n")
	if err := RegistryMirrors(runDir, certs, t.TempDir()); err == nil {
		t.Fatal("an unreadable document was taken")
	}
	if got := tree(t, certs); !maps.Equal(got, map[string]string{"docker.io/hosts.toml": "old\n"}) {
		t.Errorf("certs.d = %q", got)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 1 {
		t.Errorf("left next to certs.d: %v", entries)
	}
}

// Without documents and without an earlier run, registry-mirrors creates an empty directory.
func TestRegistryMirrorsWithoutDocuments(t *testing.T) {
	certs := filepath.Join(t.TempDir(), "containerd", "certs.d")
	if err := RegistryMirrors(t.TempDir(), certs, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(certs); err != nil || len(entries) != 0 {
		t.Errorf("certs.d = %v, %v", entries, err)
	}
}

// The cluster registry's endpoints come before the Mirror's, starting with the one the node serves.
// Each is below the mirrored host's path, is verified with the cluster CAs of the node's trust and
// gets the node's credential. A mirrored host without a Mirror also gets a hosts.toml.
func TestRegistryHostsClusterRegistry(t *testing.T) {
	runDir := runtimeDocs(t, `apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-lan}
spec: {network: {address: [192.0.2.12/24]}}
---
apiVersion: k8s.chalkos.dev/v1alpha1
kind: ClusterRegistry
metadata: {name: cluster}
spec: {mirrors: [docker.io, registry.k8s.io], endpoints: ["fd00::11", "192.0.2.12"], port: 5000}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: hub}
spec: {registry: docker.io, endpoints: ["https://mirror.example"]}
`)
	got, err := registryFiles(runDir, "/run/containerd/certs.d", true)
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "\n[host.\"https://%s:5000/v2/%s\"]\n  capabilities = [\"pull\", \"resolve\"]\n  override_path = true\n  ca = \"/run/chalkos/node/cluster-ca.pem\"\n  client = \"/run/containerd/certs.d/k8s-registry-client.pem\"\n"
	want := map[string]string{
		"docker.io/hosts.toml": "server = \"https://registry-1.docker.io\"\n" +
			fmt.Sprintf(endpoint, "192.0.2.12", "docker.io") +
			fmt.Sprintf(endpoint, "[fd00::11]", "docker.io") +
			"\n[host.\"https://mirror.example\"]\n  capabilities = [\"pull\", \"resolve\"]\n",
		"registry.k8s.io/hosts.toml": "server = \"https://registry.k8s.io\"\n" +
			fmt.Sprintf(endpoint, "192.0.2.12", "registry.k8s.io") +
			fmt.Sprintf(endpoint, "[fd00::11]", "registry.k8s.io"),
	}
	if !maps.Equal(got, want) {
		t.Errorf("hosts = %q, want %q", got, want)
	}
}

// If the node's credential is granted, registry-mirrors writes its certificate chain and key for
// containerd to present to the cluster registry. Only root can read the file.
func TestRegistryMirrorsClientCredential(t *testing.T) {
	credentials := t.TempDir()
	write(t, filepath.Join(credentials, nodetrust.CertificateCredential), "CERT\n")
	write(t, filepath.Join(credentials, nodetrust.KeyCredential), "KEY\n")
	certs := filepath.Join(t.TempDir(), "certs.d")
	if err := RegistryMirrors(runtimeDocs(t, mirrors), certs, credentials); err != nil {
		t.Fatal(err)
	}
	client := filepath.Join(certs, clientFile)
	if data, err := os.ReadFile(client); err != nil || string(data) != "CERT\nKEY\n" {
		t.Errorf("the client credential = %q, %v", data, err)
	}
	if info, err := os.Stat(client); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the client credential: %v, %v", info, err)
	}
}

// A Registry with clientCertificate: cluster makes containerd present the node's credential to its
// host: in the host's own hosts.toml, with any ca or none and also without a Mirror, and as a
// Mirror endpoint. The registry that such an endpoint mirrors does not get it, and neither does the
// host of a Registry without clientCertificate. A Registry with insecure gets neither a ca nor the
// credential, also at an https:// endpoint.
func TestRegistryHostsClientCertificate(t *testing.T) {
	otherCluster, err := pki.NewCA("test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	runDir := runtimeDocs(t, fmt.Sprintf(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: nodes}
spec: {host: "[fd00::11]:5000", ca: cluster, clientCertificate: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: lab}
spec: {host: "192.0.2.11:5000", ca: %q, clientCertificate: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: public}
spec: {host: public.example, clientCertificate: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: other}
spec: {host: other.example, ca: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: plain}
spec: {host: "10.0.0.5:5000", insecure: true, ca: cluster, clientCertificate: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec:
  registry: ghcr.io
  endpoints:
    - https://[fd00::11]:5000/v2/ghcr.io
    - https://192.0.2.11:5000/v2/ghcr.io
    - https://public.example
    - https://other.example
    - http://10.0.0.5:5000
    - https://10.0.0.5:5000
`, otherCluster.Certificate))
	const (
		ca       = "ca = \"/run/chalkos/node/cluster-ca.pem\"\n"
		labCA    = "ca = \"/run/containerd/certs.d/192.0.2.11:5000/ca.crt\"\n"
		client   = "client = \"/run/containerd/certs.d/k8s-registry-client.pem\"\n"
		endpoint = "\n[host.%q]\n  capabilities = [\"pull\", \"resolve\"]\n"
	)
	for name, tc := range map[string]struct {
		credential bool
		want       map[string]string
	}{
		"with the node's credential": {
			credential: true,
			want: map[string]string{
				"[fd00::11]:5000/hosts.toml": ca + client + "server = \"https://[fd00::11]:5000\"\n",
				"192.0.2.11:5000/hosts.toml": "ca = \"ca.crt\"\n" + client + "server = \"https://192.0.2.11:5000\"\n",
				"192.0.2.11:5000/ca.crt":     otherCluster.Certificate,
				"public.example/hosts.toml":  client + "server = \"https://public.example\"\n",
				"other.example/hosts.toml":   ca + "server = \"https://other.example\"\n",
				"10.0.0.5:5000/hosts.toml":   "server = \"http://10.0.0.5:5000\"\n",
				"ghcr.io/hosts.toml": "server = \"https://ghcr.io\"\n" +
					fmt.Sprintf(endpoint, "https://[fd00::11]:5000/v2/ghcr.io") + "  override_path = true\n  " + ca + "  " + client +
					fmt.Sprintf(endpoint, "https://192.0.2.11:5000/v2/ghcr.io") + "  override_path = true\n  " + labCA + "  " + client +
					fmt.Sprintf(endpoint, "https://public.example") + "  " + client +
					fmt.Sprintf(endpoint, "https://other.example") + "  " + ca +
					fmt.Sprintf(endpoint, "http://10.0.0.5:5000") +
					fmt.Sprintf(endpoint, "https://10.0.0.5:5000"),
			},
		},
		// containerd refuses every pull through a hosts.toml whose client file is missing, so no file
		// names it before the node has a certificate.
		"without the node's credential": {
			want: map[string]string{
				"[fd00::11]:5000/hosts.toml": ca + "server = \"https://[fd00::11]:5000\"\n",
				"192.0.2.11:5000/hosts.toml": "ca = \"ca.crt\"\nserver = \"https://192.0.2.11:5000\"\n",
				"192.0.2.11:5000/ca.crt":     otherCluster.Certificate,
				"other.example/hosts.toml":   ca + "server = \"https://other.example\"\n",
				"10.0.0.5:5000/hosts.toml":   "server = \"http://10.0.0.5:5000\"\n",
				"ghcr.io/hosts.toml": "server = \"https://ghcr.io\"\n" +
					fmt.Sprintf(endpoint, "https://[fd00::11]:5000/v2/ghcr.io") + "  override_path = true\n  " + ca +
					fmt.Sprintf(endpoint, "https://192.0.2.11:5000/v2/ghcr.io") + "  override_path = true\n  " + labCA +
					fmt.Sprintf(endpoint, "https://public.example") +
					fmt.Sprintf(endpoint, "https://other.example") + "  " + ca +
					fmt.Sprintf(endpoint, "http://10.0.0.5:5000") +
					fmt.Sprintf(endpoint, "https://10.0.0.5:5000"),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := registryFiles(runDir, "/run/containerd/certs.d", tc.credential)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("hosts = %q, want %q", got, tc.want)
			}
		})
	}
}

// containerd uses the directory _default for every host without a directory of its own. A Registry
// for a host of that name must not make it present the node's credential to all of them.
func TestRegistryHostsRefusesDefaultClientCertificate(t *testing.T) {
	runDir := runtimeDocs(t, `apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: default}
spec: {host: _default, clientCertificate: cluster}
`)
	if got, err := registryFiles(runDir, "/run/containerd/certs.d", true); err == nil {
		t.Errorf("hosts = %q, want an error", got)
	}
}

func nodeDocs(t *testing.T, typ string) string {
	t.Helper()
	return runtimeDocs(t, "apiVersion: k8s.chalkos.dev/v1alpha1\nkind: Node\nmetadata: {name: default}\nspec: {type: "+typ+"}\n")
}

// A control plane gets etcd's directory, which only root can read, and the table that marks packets
// to its ports. The table is replaced in one transaction.
func TestControlPlane(t *testing.T) {
	etcd := filepath.Join(t.TempDir(), "lib", "etcd")
	r := &tooltest.Runner{}
	if err := ControlPlane(context.Background(), r, nodeDocs(t, "controlplane"), etcd, "0x02000000"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(etcd); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("etcd's directory: %v, %v", info, err)
	}
	if !slices.Equal(r.Calls, []string{"nft -f -"}) {
		t.Fatalf("calls = %q", r.Calls)
	}
	const want = `table inet k8s-controlplane
delete table inet k8s-controlplane
table inet k8s-controlplane {
  chain input {
    type filter hook input priority filter - 1; policy accept;
    meta mark & 0x02000000 == 0x02000000 meta mark set meta mark ^ 0x02000000
    tcp dport { 6443, 2379, 2380 } meta mark set meta mark | 0x02000000
  }
  chain clear {
    type filter hook input priority filter + 1; policy accept;
    meta mark & 0x02000000 == 0x02000000 meta mark set meta mark ^ 0x02000000
  }
}
`
	if got := string(r.Cmds[0].Stdin); got != want {
		t.Errorf("ruleset:\n%s\nwant:\n%s", got, want)
	}
}

// The permissions of an existing etcd directory are changed so that only root can read it.
func TestControlPlaneKeepsEtcd(t *testing.T) {
	etcd := filepath.Join(t.TempDir(), "etcd")
	write(t, filepath.Join(etcd, "member", "snap"), "data")
	if err := os.Chmod(etcd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ControlPlane(context.Background(), &tooltest.Runner{}, nodeDocs(t, "controlplane"), etcd, ""); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(etcd); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("etcd's directory: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(etcd, "member", "snap")); err != nil {
		t.Error(err)
	}
}

// A worker deletes the table if it exists, and creates no etcd directory.
func TestControlPlaneWorker(t *testing.T) {
	for name, tc := range map[string]struct {
		rules []tooltest.Rule
		want  []string
	}{
		"with the table": {want: []string{"nft list table inet k8s-controlplane", "nft delete table inet k8s-controlplane"}},
		"without the table": {
			rules: []tooltest.Rule{{Prefix: "nft list", Err: errors.New("no such table")}},
			want:  []string{"nft list table inet k8s-controlplane"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			etcd := filepath.Join(t.TempDir(), "etcd")
			r := &tooltest.Runner{Rules: tc.rules}
			if err := ControlPlane(context.Background(), r, nodeDocs(t, "worker"), etcd, "0x02000000"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(r.Calls, tc.want) {
				t.Errorf("calls = %q, want %q", r.Calls, tc.want)
			}
			if !r.Cmds[0].Quiet {
				t.Error("the table's listing is not quiet")
			}
			if _, err := os.Stat(etcd); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a worker's etcd directory: %v", err)
			}
		})
	}
}

// Without the firewall's mark no table is changed. A node without a Node document is not a control
// plane.
func TestControlPlaneWithoutFirewall(t *testing.T) {
	etcd := filepath.Join(t.TempDir(), "etcd")
	r := &tooltest.Runner{}
	if err := ControlPlane(context.Background(), r, t.TempDir(), etcd, ""); err != nil {
		t.Fatal(err)
	}
	if len(r.Calls) != 0 {
		t.Errorf("calls = %q", r.Calls)
	}
	if _, err := os.Stat(etcd); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("etcd's directory without a Node: %v", err)
	}
}

// The unit fails if nft refuses the ruleset or cannot delete the table.
func TestControlPlaneFails(t *testing.T) {
	r := &tooltest.Runner{Rules: []tooltest.Rule{{Prefix: "nft -f", Err: errors.New("refused")}}}
	if err := ControlPlane(context.Background(), r, nodeDocs(t, "controlplane"), filepath.Join(t.TempDir(), "etcd"), "0x02000000"); err == nil {
		t.Error("a refused ruleset did not fail")
	}
	r = &tooltest.Runner{Rules: []tooltest.Rule{{Prefix: "nft delete", Err: errors.New("busy")}}}
	if err := ControlPlane(context.Background(), r, nodeDocs(t, "worker"), filepath.Join(t.TempDir(), "etcd"), "0x02000000"); err == nil {
		t.Error("a failed deletion did not fail")
	}
}

// The firewall's mark must be a single bit.
func TestParseMark(t *testing.T) {
	if got, err := ParseMark("0x2000000"); err != nil || got != "0x02000000" {
		t.Errorf("parseMark = %q, %v", got, err)
	}
	for _, s := range []string{"", "0", "0x3", "mark", "0x100000000", "1; flush ruleset"} {
		if _, err := ParseMark(s); err == nil {
			t.Errorf("ParseMark(%q) accepted", s)
		}
	}
}

// TestRegistryCredentials checks that the kubelet's credential provider files are written from the
// node's Registry documents, with the password from the unit's credentials. The files for the
// kubelet's config and flags must not contain a password.
func TestRegistryCredentials(t *testing.T) {
	runDir, creds, out := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "credential-provider")
	docs, err := config.Parse(strings.NewReader(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: hub}
spec: {host: docker.io, username: hub-bot, password: {secretRef: {name: hub, key: token}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := slot.WriteRuntime(runDir, docs, nil, nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(creds, "secret_hub.token"), "hub-s3cret")
	if err := RegistryCredentials(runDir, creds, out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, "credentials.json"))
	if want := `{"docker.io":{"username":"hub-bot","password":"hub-s3cret"}}`; err != nil || string(data) != want {
		t.Errorf("credentials.json = %s, %v; want %s", data, err, want)
	}
	for _, f := range []string{"config.json", "flags"} {
		if data, err := os.ReadFile(filepath.Join(out, f)); err != nil || strings.Contains(string(data), "hub-s3cret") {
			t.Errorf("%s = %s, %v", f, data, err)
		}
	}
}

// TestContainerdConfig checks that the pod sandbox's image from the node's Cluster document becomes
// containerd's pinned sandbox image. Without a Cluster document nothing is set.
func TestContainerdConfig(t *testing.T) {
	const pause = "registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4"
	for name, tc := range map[string]struct{ yaml, want string }{
		"Cluster": {"apiVersion: k8s.chalkos.dev/v1alpha1\nkind: Cluster\nmetadata: {name: default}\nspec: {images: {pause: \"" + pause + "\"}}\n",
			"version = 4\n\n[plugins.\"io.containerd.cri.v1.images\".pinned_images]\n  sandbox = \"" + pause + "\"\n"},
		"no Cluster": {"apiVersion: oci.chalkos.dev/v1alpha1\nkind: Registry\nmetadata: {name: lan}\nspec: {host: \"10.0.0.5:5000\"}\n",
			"version = 4\n"},
	} {
		t.Run(name, func(t *testing.T) {
			runDir := t.TempDir()
			docs, err := config.Parse(strings.NewReader(tc.yaml))
			if err != nil {
				t.Fatal(err)
			}
			if err := slot.WriteRuntime(runDir, docs, nil, nil); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "conf.d", "chalkos.toml")
			if err := ContainerdConfig(runDir, file); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != tc.want {
				t.Errorf("%s = %q, %v; want %q", file, data, err, tc.want)
			}
		})
	}
}

// write writes content to path and creates its directory.
func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
