package translate

import (
	"net/netip"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	"github.com/chalkos-dev/chalkos/pkg/config"
)

// nodeSpec is the spec of the Kubernetes Node.
type nodeSpec struct {
	Type       string            `json:"type"`
	ProviderID *string           `json:"providerID"`
	Labels     map[string]string `json:"labels"`
	Taints     []struct {
		Key    string  `json:"key"`
		Value  *string `json:"value"`
		Effect string  `json:"effect"`
	} `json:"taints"`
	KubeletExtraArgs map[string]string `json:"kubeletExtraArgs"`
	// NodeIP sets how the node gets its addresses. If Addresses is nil, the static ones are used.
	// If ValidSubnets is nil, the Cluster's are used.
	NodeIP struct {
		Addresses    []string `json:"addresses"`
		ValidSubnets []string `json:"validSubnets"`
	} `json:"nodeIP"`
	// VIP.Interface is the interface to which a control plane adds the Cluster's VIP. If it is nil,
	// that is the interface with the node's address of the VIP's family.
	VIP struct {
		Interface *string `json:"interface"`
	} `json:"vip"`
}

// clusterSpec is the spec of the Kubernetes Cluster. Families, addresses and ranges decode into
// their types, because the schema's enum and its formats ip and cidr have checked them. A value
// that no schema checked fails to decode.
type clusterSpec struct {
	// Endpoint and VIP.EndpointRef reference core Endpoint documents.
	Endpoint struct {
		EndpointRef config.EndpointRef `json:"endpointRef"`
	} `json:"endpoint"`
	Domain                         string                            `json:"domain"`
	AllowSchedulingOnControlPlanes bool                              `json:"allowSchedulingOnControlPlanes"`
	IPFamilies                     []nodeip.Family                   `json:"ipFamilies"`
	PodCIDRs                       kubernetes.ByFamily[netip.Prefix] `json:"podCIDRs"`
	ServiceCIDRs                   kubernetes.ByFamily[netip.Prefix] `json:"serviceCIDRs"`
	DNSIPs                         kubernetes.ByFamily[*netip.Addr]  `json:"dnsIPs"`
	NodeCIDRMaskSizes              kubernetes.ByFamily[int]          `json:"nodeCIDRMaskSizes"`
	NodeIP                         kubernetes.NodeIP                 `json:"nodeIP"`
	VIP                            struct {
		EndpointRef *config.EndpointRef `json:"endpointRef"`
		Mode        string              `json:"mode"`
	} `json:"vip"`
	ServiceAccount kubernetes.ServiceAccount    `json:"serviceAccount"`
	ExtraArgs      map[string]map[string]string `json:"extraArgs"`
	Images         clusterImages                `json:"images"`
}

// clusterImages is the Cluster's images block.
type clusterImages struct {
	APIServer         string `json:"apiServer"`
	ControllerManager string `json:"controllerManager"`
	Scheduler         string `json:"scheduler"`
	Proxy             string `json:"proxy"`
	Etcd              string `json:"etcd"`
	CoreDNS           string `json:"coredns"`
	Pause             string `json:"pause"`
	// Flannel is empty on an image without flannel, because its schema does not have this field.
	Flannel string `json:"flannel"`
}

// images returns the cluster's images in the form of the cluster file.
func (i clusterImages) images() kubernetes.Images {
	return kubernetes.Images{
		KubeAPIServer: i.APIServer, KubeControllerManager: i.ControllerManager, KubeScheduler: i.Scheduler,
		KubeProxy: i.Proxy, Etcd: i.Etcd, CoreDNS: i.CoreDNS, Pause: i.Pause, Flannel: i.Flannel,
	}
}

// flannelSpec is the spec of the Flannel document. Its ranges decode like those of clusterSpec.
type flannelSpec struct {
	MTU                *int           `json:"mtu"`
	VXLANSourceSubnets []netip.Prefix `json:"vxlanSourceSubnets"`
}

type addonSpec struct {
	Objects []map[string]any `json:"objects"`
}
