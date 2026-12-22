package pki

// Names of the Kubernetes certificates and trusted values in chalkd's status, in
// CertificateStatus.name and TrustStatus.name. The names of the OS's are in pkg/client.
const (
	// NameKubernetesCA is the cluster's CA.
	NameKubernetesCA = "Kubernetes CA"
	// NameFrontProxyCA is the CA of the API server's front proxy.
	NameFrontProxyCA = "front-proxy CA"
	// NameEtcdCA is etcd's CA.
	NameEtcdCA = "etcd CA"
	// NameKubeletServingCA is the CA of the kubelets' serving certificates.
	NameKubeletServingCA = "kubelet serving CA"
	// NameControlPlane stands for all leaf certificates of the control plane. The status shows the
	// one that expires first.
	NameControlPlane = "Kubernetes control plane"
	// NameKubeletClient is the kubelet's client certificate.
	NameKubeletClient = "kubelet client"
	// NameKubeletServing is the kubelet's serving certificate.
	NameKubeletServing = "kubelet serving"
	// NameKubernetesMaterials stands for the certificates of materials the node cannot read.
	NameKubernetesMaterials = "Kubernetes materials"
	// NameServiceAccountKeys is the keys that sign service-account tokens.
	NameServiceAccountKeys = "service-account keys"
	// NameEncryptionKeys is the keys with which the API server encrypts secrets.
	NameEncryptionKeys = "encryption keys"
)
