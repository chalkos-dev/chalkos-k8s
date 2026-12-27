package node

import (
	"os"
	"path/filepath"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// Paths are where the node keeps the files of its Kubernetes State. Tests use temporary
// directories.
type Paths struct {
	// StateDir is the flavor's state directory, with the bootstrap and etcd markers and the pinned
	// addresses.
	StateDir string
	// Credentials is the unit's credentials directory, with the materials granted to the node.
	Credentials string
	// Cluster is the file with the cluster that chalkd builds from the node's config and image.
	Cluster string
	// Image is the file with the image's Kubernetes facts. It exists only on images with
	// Kubernetes.
	Image string
	// NodeFile is the file with the node's Kubernetes settings, rendered by the output k8s-cluster.
	NodeFile string
	// RunDir receives the kubelet's files, the certificates and the static pods.
	RunDir string
	// PKI is where the static pods find the certificates.
	PKI string
	// KubeletPKI is the kubelet's certificate directory on VAR.
	KubeletPKI string
	// EtcdData is etcd's data directory on VAR.
	EtcdData string
}

// DefaultPaths returns the paths on a node.
func DefaultPaths() Paths {
	return Paths{
		StateDir:    "/var/lib/k8s",
		Credentials: os.Getenv("CREDENTIALS_DIRECTORY"),
		Cluster:     kubernetes.ClusterFile,
		Image:       kubernetes.ImageFile,
		NodeFile:    kubernetes.NodeFile,
		RunDir:      kubernetes.RunDir,
		PKI:         kubernetes.PKIDir,
		KubeletPKI:  "/var/lib/kubelet/pki",
		EtcdData:    kubernetes.EtcdDataDir,
	}
}

func (p Paths) Manifests() string  { return filepath.Join(p.RunDir, "manifests") }
func (p Paths) KubeletDir() string { return filepath.Join(p.RunDir, "kubelet") }

// BootstrappedMarker marks the node as a bootstrapped control plane, which renders its static pods
// at boot.
func (p Paths) BootstrappedMarker() string { return filepath.Join(p.StateDir, "bootstrapped") }

// NodeIP is the file with the addresses the node picked, one per line, starting with the primary
// family's.
func (p Paths) NodeIP() string { return filepath.Join(p.RunDir, "node-ip") }

// VXLAN is the file with what the firewall's VXLAN rule accepts, written by vxlan.Accept.Marshal.
func (p Paths) VXLAN() string { return filepath.Join(p.RunDir, "vxlan") }

// Pin is the file with the addresses a control-plane node was pinned to when it became an etcd
// member. Its etcd peers and the certificates identify it by them, so every later boot uses exactly
// these.
func (p Paths) Pin() string { return filepath.Join(p.StateDir, "node-ip") }

// PrepareError is the file with the reason why the last preparation failed, for example that no
// address of the node matched.
func (p Paths) PrepareError() string { return filepath.Join(p.RunDir, "prepare.error") }

// PreparedMarker marks that Prepare finished. chalkd starts earlier at boot and must not read files
// that are still being written.
func (p Paths) PreparedMarker() string { return filepath.Join(p.RunDir, "prepared") }

// ForcedEtcdMarker marks that an etcd with --force-new-cluster may run. A reboot ends that etcd and
// empties RunDir.
func (p Paths) ForcedEtcdMarker() string { return filepath.Join(p.RunDir, "etcd-forced") }

// LeftMarker marks that the node left etcd. It can join the cluster again only after a reinstall.
func (p Paths) LeftMarker() string { return filepath.Join(p.StateDir, "left") }

// EtcdInitialCluster is the file with etcd's initial cluster, on a node that joined an existing
// cluster.
func (p Paths) EtcdInitialCluster() string { return filepath.Join(p.StateDir, "etcd-initial-cluster") }

// EtcdInitialisedMarker marks that etcd was ready after the bootstrap, so its data must exist.
func (p Paths) EtcdInitialisedMarker() string { return filepath.Join(p.StateDir, "etcd-initialised") }

// JoiningMarker marks that the node started joining the cluster, and contains the endpoint. From
// then on the node may be an etcd member, so it never bootstraps its own cluster.
func (p Paths) JoiningMarker() string { return filepath.Join(p.StateDir, "joining") }

// Kubeconfig is the kubelet's kubeconfig. chalkd also uses it to read the Node.
func (p Paths) Kubeconfig() string { return filepath.Join(p.KubeletDir(), "kubeconfig") }

// KubeletCA is the bundle of Kubernetes CAs the kubelet trusts.
func (p Paths) KubeletCA() string { return filepath.Join(p.KubeletDir(), "ca.crt") }

// KubeletConfig is the kubelet's configuration file.
func (p Paths) KubeletConfig() string { return filepath.Join(p.KubeletDir(), "config.json") }

// KubeletClient is the link in the kubelet's certificate store to its newest client certificate.
func (p Paths) KubeletClient() string {
	return filepath.Join(p.KubeletPKI, "kubelet-client-current.pem")
}

// OldPKI is the directory with the certificates from before the last replacement. They stay until
// the next one, because running containers keep the directory they mounted until the kubelet
// restarts each pod with the new one.
func (p Paths) OldPKI() string { return p.PKI + ".old" }

// pkiLock is the lock file for writing the control plane's certificates. The preparation, a
// separate process, and chalkd's renewal both write them.
func (p Paths) pkiLock() string { return filepath.Join(p.RunDir, ".pki.lock") }
