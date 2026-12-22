package kubernetes

// Directories and files of Kubernetes on a node.
const (
	// RunDir holds the files the preparation writes at boot: the kubelet's files, the control
	// plane's certificates and static pods, and the credential provider's files.
	RunDir = "/run/k8s"
	// ClusterDir is the directory of the output k8s-cluster, with ClusterFile and NodeFile.
	ClusterDir = "/run/chalkos/outputs/k8s-cluster"
	// ClusterFile has the cluster that the output k8s-cluster renders from the node's documents and
	// image.
	ClusterFile = ClusterDir + "/cluster.json"
	// NodeFile has the node's Kubernetes settings, also rendered by the output k8s-cluster.
	NodeFile = ClusterDir + "/node.json"
	// PKIDir holds the control plane's certificates, which its static pods mount.
	PKIDir = RunDir + "/pki"
	// CredentialProviderDir holds the files of the kubelet's image credential provider. The Nix
	// module must use the same directory.
	CredentialProviderDir = RunDir + "/credential-provider"
	// ImageFile has the image's flavor facts, including its Kubernetes release and CNI.
	ImageFile = "/etc/chalkos/flavor-facts.json"
	// EtcdDataDir is etcd's data directory on VAR.
	EtcdDataDir = "/var/lib/etcd"
)
