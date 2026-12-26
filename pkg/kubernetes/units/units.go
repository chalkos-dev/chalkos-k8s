// Package units implements the commands of the k8s flavor's units, except for the preparation. They
// set up the control plane's ports and etcd's directory, containerd's settings and registry hosts,
// and the kubelet's registry credentials. Each reads the node's documents from chalkos's runtime
// directory.
package units

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/clusterregistry"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/credprovider"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/translate"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/config/slot"
	"github.com/chalkos-dev/chalkos/pkg/imageref"
	"github.com/chalkos-dev/chalkos/pkg/nodetrust"
	"github.com/chalkos-dev/chalkos/pkg/tool"
)

// Paths on the running node that the units' commands read and write.
const (
	// RunDir is chalkos's runtime directory, with the node's documents for its services.
	RunDir = "/run/chalkos"
	// EtcdDir holds etcd's data on a control plane.
	EtcdDir = "/var/lib/etcd"
	// CertsDir is containerd's config_path. It has a directory with a hosts.toml for each registry.
	CertsDir = "/run/containerd/certs.d"
)

// ControlPlaneTable is the nftables table, of the inet family, that marks packets to the control
// plane's ports on a control plane.
const ControlPlaneTable = "k8s-controlplane"

// ParseMark reads a packet mark with a single bit in nft's notation, such as 0x02000000.
func ParseMark(s string) (string, error) {
	n, err := strconv.ParseUint(s, 0, 32)
	if err != nil || n == 0 || n&(n-1) != 0 {
		return "", fmt.Errorf("takes a packet mark bit such as 0x02000000, not %q", s)
	}
	return fmt.Sprintf("0x%08x", n), nil
}

// deleteControlPlaneTable is the ruleset that deletes the table. It declares the table first, so
// that nft accepts it whether or not the table exists.
const deleteControlPlaneTable = "table inet " + ControlPlaneTable + "\n" +
	"delete table inet " + ControlPlaneTable + "\n"

// controlPlaneRuleset returns the table that marks TCP to the ports 6443, 2379 and 2380 with mark.
// It is replaced in one transaction. Its input chain runs before the firewall's and clears the mark
// first, so that only this rule can set it. Its clear chain runs after the firewall's and removes
// the mark again.
func controlPlaneRuleset(mark string) string {
	clear := fmt.Sprintf("meta mark & %[1]s == %[1]s meta mark set meta mark ^ %[1]s", mark)
	return deleteControlPlaneTable + fmt.Sprintf(`table inet %[1]s {
  chain input {
    type filter hook input priority filter - 1; policy accept;
    %[2]s
    tcp dport { 6443, 2379, 2380 } meta mark set meta mark | %[3]s
  }
  chain clear {
    type filter hook input priority filter + 1; policy accept;
    %[2]s
  }
}
`, ControlPlaneTable, clear, mark)
}

// ControlPlane creates etcdDir, which only root can read, if the Node document below runDir makes
// the node a control plane.
//
// If mark is set, it also loads the table that marks packets to the control plane's ports. On any
// other node it deletes this table. The table only sets a mark, because the NixOS firewall drops
// what its own input chain does not accept, whatever other tables do. The firewall accepts packets
// with the mark (see modules/k8s/firewall.nix). Reloading the firewall does not change the table.
func ControlPlane(ctx context.Context, r tool.Runner, runDir, etcdDir, mark string) error {
	docs, err := slot.ReadRuntime(runDir)
	if err != nil {
		return err
	}
	isControlPlane := translate.NodeType(docs) == k8s.KindControlPlane
	if isControlPlane {
		if err := os.MkdirAll(filepath.Dir(etcdDir), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(etcdDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := os.Chmod(etcdDir, 0o700); err != nil {
			return err
		}
	}
	if mark == "" {
		return nil
	}
	ruleset := deleteControlPlaneTable
	if isControlPlane {
		ruleset = controlPlaneRuleset(mark)
	}
	_, err = r.Exec(ctx, tool.Cmd{Name: "nft", Args: []string{"-f", "-"}, Stdin: []byte(ruleset)})
	return err
}

// clientFile is the file below containerd's config_path with the node's certificate chain and key.
// Only root can read it. containerd presents them to the cluster registry's endpoints and to the
// host of each Registry with clientCertificate: cluster. It verifies the node certificates of the
// cluster registry's endpoints with the cluster CAs of the node's trust, which chalkd keeps
// current. containerd reads both files again for every pull.
const clientFile = "k8s-registry-client.pem"

// registryFiles returns the files below containerd's config_path dir for each registry in the node's
// Mirror, Registry and ClusterRegistry documents below runDir. The keys are paths relative to dir.
// The cluster registry's endpoints come first, starting with the one that this node serves. A
// Registry with a ca also gets the file of its PEM bundle. The ca verifies the Registry's host as a
// server and as a Mirror endpoint, and clientCertificate: cluster makes containerd present
// clientFile to the host in both places.
//
// client says whether dir gets clientFile. Without it no hosts.toml names the file, because
// containerd refuses every pull through a hosts.toml whose client file is missing.
func registryFiles(runDir, dir string, client bool) (map[string]string, error) {
	docs, err := slot.ReadRuntime(runDir)
	if err != nil {
		return nil, err
	}
	r, err := config.RegistriesOf(docs, nil)
	if err != nil {
		return nil, err
	}
	cluster, ok, err := translate.ClusterRegistry(docs)
	if err != nil {
		return nil, err
	}
	clusterCA := filepath.Join(nodetrust.Dir, nodetrust.ClusterCAFile)
	// tlsFiles returns the CA file that verifies the Registry's host and the file with the
	// certificate that containerd presents to it. Each is empty for none.
	//
	// A Registry with insecure gets neither, because with one of them containerd would try HTTPS
	// first at an http:// address. An https:// Mirror endpoint of such a Registry goes without them
	// too, although chalkd uses both there.
	tlsFiles := func(login config.RegistryCredentials) (caFile, certificateFile string) {
		if login.Insecure {
			return "", ""
		}
		switch login.CA {
		case "":
		case config.CAFromCluster:
			caFile = clusterCA
		default:
			caFile = filepath.Join(dir, registryDir(login.Host), "ca.crt")
		}
		if client && login.ClientCertificate {
			certificateFile = filepath.Join(dir, clientFile)
		}
		return caFile, certificateFile
	}
	// The keys are in RegistryHost's form, so that a registry has one list under any of its names.
	first := map[string][]config.HostEndpoint{}
	add := func(registry string, endpoints ...config.HostEndpoint) {
		reg, _ := imageref.RegistryHost(registry)
		first[reg] = append(first[reg], endpoints...)
	}
	if ok {
		e := config.HostEndpoint{OverridePath: true, CA: clusterCA}
		if client {
			e.Client = filepath.Join(dir, clientFile)
		}
		for host, urls := range cluster.MirrorURLs(clusterregistry.Addrs(config.StaticAddresses(docs))) {
			for _, u := range urls {
				e.URL = u
				add(host, e)
			}
		}
	}
	// HostsTOML writes a Mirror's endpoints without a ca and a client certificate. Listing them
	// here, in the Mirror's order, gives each those of the Registry for its own host, as chalkd does.
	for _, m := range r.Mirrors {
		for _, endpoint := range m.Endpoints {
			u, _ := url.Parse(endpoint) // Already checked by RegistriesOf.
			_, override := config.EndpointRoot(u.Path)
			e := config.HostEndpoint{URL: endpoint, OverridePath: override}
			if login, ok := r.Login(u.Host); ok {
				e.CA, e.Client = tlsFiles(login)
			}
			add(m.Registry, e)
		}
	}
	for _, login := range r.Logins {
		// containerd does not verify a localhost registry unless its file names the server. The entry
		// makes HostsTOML name it for a registry with a ca or a client certificate but without a
		// Mirror.
		if caFile, certificateFile := tlsFiles(login); caFile != "" || certificateFile != "" {
			add(login.Host)
		}
	}
	files := map[string]string{}
	for host, hosts := range r.HostsTOML(first) {
		files[filepath.Join(host, "hosts.toml")] = hosts
	}
	for _, login := range r.Logins {
		caFile, certificateFile := tlsFiles(login)
		if caFile == "" && certificateFile == "" {
			continue
		}
		host := registryDir(login.Host)
		if host == "_default" {
			return nil, fmt.Errorf("registry %q cannot have a host-specific CA or client certificate", host)
		}
		// Root settings apply to the server. Each Mirror endpoint has its own.
		var rootSettings string
		if caFile != "" {
			if login.CA != config.CAFromCluster {
				caFile = "ca.crt" // relative to the hosts.toml
				files[filepath.Join(host, caFile)] = login.CA
			}
			rootSettings += fmt.Sprintf("ca = %q\n", caFile)
		}
		if certificateFile != "" {
			rootSettings += fmt.Sprintf("client = %q\n", certificateFile)
		}
		path := filepath.Join(host, "hosts.toml")
		files[path] = rootSettings + files[path]
	}
	return files, nil
}

// registryDir returns the directory below containerd's config_path for a registry host that
// RegistriesOf has checked.
func registryDir(host string) string {
	reg, _ := imageref.RegistryHost(host)
	if reg == imageref.DockerHub {
		return "docker.io"
	}
	return reg
}

// nodeCredential returns the node's certificate chain and key in one PEM file. credentials is the
// $CREDENTIALS_DIRECTORY of a unit that is granted the pseudo-material node. The result is empty
// before the node has a certificate.
func nodeCredential(credentials string) ([]byte, error) {
	var pem []byte
	for _, name := range []string{nodetrust.CertificateCredential, nodetrust.KeyCredential} {
		data, err := os.ReadFile(filepath.Join(credentials, name))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		pem = append(pem, data...)
	}
	return pem, nil
}

// RegistryMirrors writes containerd's hosts.toml files from the node's documents below runDir to
// dir. It also writes the node's credential from credentials, which containerd presents to the
// cluster registry and to the host of each Registry with clientCertificate: cluster.
//
// The files are written to a new directory next to dir, which then replaces dir in one rename. Each
// file that containerd opens is therefore complete. A pull opens several, a hosts.toml and then the
// files it names, so one that runs during the exchange can read files of both runs. It fails if the
// new run no longer has a file that the old hosts.toml names, and the next attempt reads the new
// files only. If a document cannot be read, dir does not change.
func RegistryMirrors(runDir, dir, credentials string) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".")
	if err != nil {
		return err
	}
	// After the swap, tmp has the old files.
	defer os.RemoveAll(tmp)
	client, err := nodeCredential(credentials)
	if err != nil {
		return err
	}
	files, err := registryFiles(runDir, dir, client != nil)
	if err != nil {
		return err
	}
	if client != nil {
		if err := os.WriteFile(filepath.Join(tmp, clientFile), client, 0o600); err != nil {
			return err
		}
	}
	for name, contents := range files {
		if !filepath.IsLocal(name) || filepath.Dir(name) == "." {
			return fmt.Errorf("invalid registry file path %q", name)
		}
		path := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			return err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	err = unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dir, unix.RENAME_EXCHANGE)
	if errors.Is(err, unix.ENOENT) {
		return os.Rename(tmp, dir)
	}
	if err != nil {
		return &os.LinkError{Op: "exchange", Old: tmp, New: dir, Err: err}
	}
	return nil
}

// ContainerdConfig writes the containerd settings from the node's Cluster document below runDir to
// file, which containerd's config imports. The only setting is the pod sandbox's image. Without a
// Cluster document the file sets nothing, and containerd uses its default sandbox image.
func ContainerdConfig(runDir, file string) error {
	docs, err := slot.ReadRuntime(runDir)
	if err != nil {
		return err
	}
	pause, err := translate.SandboxImage(docs)
	if err != nil {
		return err
	}
	// containerd refuses an imported file with a newer version than its own config, which has
	// version 4 (see containerd.nix).
	text := "version = 4\n"
	if pause != "" {
		text += fmt.Sprintf("\n[plugins.\"io.containerd.cri.v1.images\".pinned_images]\n  sandbox = %q\n", pause)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteFile(file, []byte(text), 0o644)
}

// RegistryCredentials writes the files of the kubelet's credential provider into dir, from the
// node's Registry documents below runDir. The passwords come from the directory credentials, into
// which systemd loads the unit's credentials. For this the unit is granted the Registry kind. The
// provider is this program, called as chalkos-k8s credential-provider.
func RegistryCredentials(runDir, credentials, dir string) error {
	docs, err := slot.ReadRuntime(runDir)
	if err != nil {
		return err
	}
	r, err := config.RegistriesOf(docs, slot.CredentialSecrets(credentials))
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logins := make([]credprovider.Login, len(r.Logins))
	for i, l := range r.Logins {
		logins[i] = credprovider.Login{Host: l.Host, Username: l.Username, Password: l.Password}
	}
	return credprovider.Write(dir, filepath.Dir(exe), logins)
}
