package translate

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	"github.com/chalkos-dev/chalkos/pkg/config"
)

// testImage has the facts of a flannel image.
var testImage = kubernetes.Image{Version: "1.37.1", CNI: kubernetes.CNIFlannel}

// kubernetesSet returns the minimal documents of a worker, with an endpoint, the given Cluster spec
// and more documents.
func kubernetesSet(t *testing.T, spec, more string) *config.Set {
	t.Helper()
	return kubernetesNodeSet(t, spec, "", more)
}

// kubernetesNodeSet is like kubernetesSet, but the worker's Node also has the fields in node, given
// as YAML.
func kubernetesNodeSet(t *testing.T, spec, node, more string) *config.Set {
	t.Helper()
	if node != "" {
		node = ", " + node
	}
	yaml := minimal + kubetest.ClusterDoc("default", spec) +
		kubetest.NodeDoc("default", "{type: worker"+node+"}") + more
	s, err := config.NewSet(parseDocs(t, yaml), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// flannelDoc returns a Flannel document with the name and the spec, given as YAML.
func flannelDoc(name, spec string) string {
	return "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Flannel\nmetadata: {name: " + name + "}\nspec: " + spec + "\n"
}

// withoutFlannelImage removes flannel's image from the Cluster documents. The schema of an image
// without flannel does not have this field.
func withoutFlannelImage(docs config.Documents) config.Documents {
	for _, d := range docs {
		if d.APIVersion == API && d.Kind == "Cluster" {
			delete(d.Object["spec"].(map[string]any)["images"].(map[string]any), "flannel")
		}
	}
	return docs
}

// The cluster's kind is the Kubernetes Node's type.
func TestClusterTakesTheNodesType(t *testing.T) {
	s, err := config.NewSet(parseDocs(t, minimal+
		kubetest.ClusterDoc("k", "{}")+
		kubetest.NodeDoc("cp", "{type: controlplane}")), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Cluster(s.Documents(), testImage); err != nil || c.Kind != kubernetes.KindControlPlane {
		t.Errorf("kind = %q, %v, want %q", c.Kind, err, kubernetes.KindControlPlane)
	}
}

func TestClusterFromDefaults(t *testing.T) {
	c, err := Cluster(kubernetesSet(t, "{}", "").Documents(), testImage)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != kubernetes.KindWorker || c.Endpoint != "https://10.0.0.10:6443" || c.Version != "1.37.1" || c.APIServerVersion != "1.37.1" || c.Images.KubeProxy != kubetest.DocumentImages["proxy"] || c.Images.Pause != kubetest.DocumentImages["pause"] || c.Images.Flannel != kubetest.DocumentImages["flannel"] {
		t.Errorf("cluster = %+v", c)
	}
	if c.Domain != "cluster.local" || c.PodCIDRs.IPv4 != netip.MustParsePrefix("10.244.0.0/16") || c.NodeCIDRMaskSizes.IPv4 != 24 || c.NodeIP.Timeout != 300 || c.VIP.Mode != "l2" {
		t.Errorf("defaults = %+v", c)
	}
	// The DNS address defaults to the 10th address of each service range.
	dual, err := Cluster(kubernetesSet(t, "{ipFamilies: [ipv4, ipv6]}", "").Documents(), testImage)
	if err != nil {
		t.Fatal(err)
	}
	if dual.DNSIPs.IPv4 != netip.MustParseAddr("10.96.0.10") || dual.DNSIPs.IPv6 != netip.MustParseAddr("fd00:10:96::a") || dual.NodeCIDRMaskSizes.IPv6 != 64 {
		t.Errorf("dual stack = %+v", dual)
	}
	// On a flannel image without a Flannel document, flannel uses the interface's MTU.
	if c.Flannel == nil || c.Flannel.MTU != 0 {
		t.Errorf("flannel = %+v", c.Flannel)
	}
}

// With an image of the container platform, the cluster is marked as running on that platform.
func TestClusterOfAContainerImage(t *testing.T) {
	img := testImage
	img.Container = true
	if c, err := Cluster(kubernetesSet(t, "{}", "").Documents(), img); err != nil || !c.Container {
		t.Errorf("container = %v, %v; want true", c.Container, err)
	}
}

func TestClusterFromSettings(t *testing.T) {
	s := kubernetesNodeSet(t, `{ipFamilies: [ipv6, ipv4], serviceCIDRs: {ipv4: 10.100.0.0/16}, vip: {endpointRef: {name: api}}}`,
		`kubeletExtraArgs: {v: "2"}`, flannelDoc("default", `{mtu: 1430, vxlanSourceSubnets: ["fd00:1::/64", "10.0.0.0/24"]}`))
	c, err := Cluster(s.Documents(), testImage)
	if err != nil {
		t.Fatal(err)
	}
	if c.Primary() != "ipv6" || c.DNSIPs.IPv4 != netip.MustParseAddr("10.100.0.10") || c.Flannel.MTU != 1430 || fmt.Sprint(c.Flannel.VXLANSourceSubnets) != "[fd00:1::/64 10.0.0.0/24]" || c.ExtraArgs["kubelet"]["v"] != "2" || len(c.VIP.Addresses) != 1 {
		t.Errorf("cluster = %+v", c)
	}
	none := testImage
	none.CNI = kubernetes.CNINone
	if c, err := Cluster(withoutFlannelImage(kubernetesSet(t, "{}", "").Documents()), none); err != nil || c.Flannel != nil || c.Images.Flannel != "" {
		t.Errorf("without flannel: %+v, %+v, %v", c.Flannel, c.Images, err)
	}
	// A cluster without flannel must not have an image for it.
	if _, err := Cluster(kubernetesSet(t, "{}", "").Documents(), none); err == nil || err.Error() != `Cluster "default": images.flannel: an image, but the cluster runs no flannel` {
		t.Errorf("without flannel, its image: err = %v", err)
	}
}

func TestClusterRejects(t *testing.T) {
	worker := kubetest.NodeDoc("default", "{type: worker}")
	for name, tc := range map[string]struct {
		yaml, want string
	}{
		"no Cluster": {minimal + worker, "no Cluster: the config of a node whose image runs Kubernetes holds one Cluster document"},
		"no Node": {minimal +
			kubetest.ClusterDoc("k", "{}"),
			"no Node: the config of a node whose image runs Kubernetes holds one Node document"},
		"protected kubelet flag": {minimal + kubetest.ClusterDoc("k", "{}") +
			kubetest.NodeDoc("w", `{type: worker, kubeletExtraArgs: {anonymous-auth: "true"}}`),
			`Node "w": kubeletExtraArgs: --anonymous-auth is set by chalkos and cannot be overridden`},
		// Every node reads the Cluster document, so a worker refuses the flag too.
		"protected etcd flag": {minimal + kubetest.ClusterDoc("k", `{extraArgs: {etcd: {client-cert-auth: "false"}}}`) + worker,
			`Cluster "k": extraArgs: etcd --client-cert-auth is set by chalkos and cannot be overridden`},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := config.NewSet(parseDocs(t, tc.yaml), allSchemas(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Cluster(s.Documents(), testImage); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

func TestAddonObjectsInNameOrder(t *testing.T) {
	addon := func(name string, objects ...string) string {
		var list []string
		for _, o := range objects {
			list = append(list, "{apiVersion: v1, kind: Namespace, metadata: {name: "+o+"}}")
		}
		return "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Addon\nmetadata: {name: " + name + "}\nspec: {objects: [" + strings.Join(list, ", ") + "]}\n"
	}
	s := kubernetesSet(t, "{}", addon("b", "third")+addon("a", "first", "second"))
	objects, err := AddonObjects(s.Documents())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range objects {
		names = append(names, o["metadata"].(map[string]any)["name"].(string))
	}
	if strings.Join(names, " ") != "first second third" {
		t.Errorf("objects = %v", names)
	}
}

// The node's address families come from the Cluster document.
func TestIdentityTakesTheDocumentsFamilies(t *testing.T) {
	s := kubernetesNodeSet(t, "{ipFamilies: [ipv6]}", "nodeIP: {addresses: [10.0.0.1]}", "")
	_, err := nodeOn(s, "n1")
	if err == nil || !strings.Contains(err.Error(), "an ipv4 address, but the cluster's ipFamilies are [ ipv6 ]") {
		t.Fatalf("err = %v", err)
	}
}

// The cluster has only the values of its own families.
func TestClusterKeepsTheFamiliesInUse(t *testing.T) {
	c, err := Cluster(kubernetesSet(t, `{podCIDRs: {ipv6: "fd00:1::/56"}, serviceCIDRs: {ipv6: "fd00:2::/112"},
  dnsIPs: {ipv6: "fd00:2::b"}, nodeCIDRMaskSizes: {ipv6: 60}}`, "").Documents(), testImage)
	if err != nil {
		t.Fatal(err)
	}
	// The values of other families are dropped, and only their formats are checked. An IPv4 cluster
	// therefore accepts an IPv4 range, a range with host bits and an IPv4 DNS address as its IPv6
	// values.
	if _, err := Cluster(kubernetesSet(t, `{podCIDRs: {ipv6: "10.0.0.0/8"}, serviceCIDRs: {ipv6: "fd00:2::1/112"}, dnsIPs: {ipv6: "10.0.0.1"}}`, "").Documents(), testImage); err != nil {
		t.Errorf("an ipv4 cluster checked its ipv6 values: %v", err)
	}
	want := kubernetes.ByFamily[netip.Prefix]{IPv4: netip.MustParsePrefix("10.244.0.0/16")}
	if c.PodCIDRs != want || c.ServiceCIDRs.IPv6.IsValid() || c.DNSIPs != (kubernetes.ByFamily[netip.Addr]{IPv4: netip.MustParseAddr("10.96.0.10")}) ||
		c.NodeCIDRMaskSizes != (kubernetes.ByFamily[int]{IPv4: 24}) {
		t.Errorf("cluster = %+v", c)
	}
}

// clusterOf returns the cluster of a worker with the Cluster spec and the Endpoint documents, given
// as YAML.
func clusterOf(t *testing.T, spec, endpoints string) (kubernetes.Cluster, error) {
	t.Helper()
	s, err := config.NewSet(parseDocs(t, minimal+kubetest.ClusterDoc("default", spec)+kubetest.NodeDoc("default", "{type: worker}")+endpoints), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	return Cluster(s.Documents(), testImage)
}

// The Cluster's endpoint and VIP come from the Endpoints they reference. The URL has the Endpoint's
// host, or its first address if there is no host. The VIP and all connections use the addresses.
func TestClusterFromEndpoint(t *testing.T) {
	ports := "ports: [{name: apiserver, port: 6443}, {name: chalkd, port: 50000}]"
	ref := "endpoint: {endpointRef: {name: api, port: apiserver}}"
	addr := []netip.Addr{netip.MustParseAddr("192.168.1.10")}
	for _, tc := range []struct {
		name, spec, endpoints string
		url                   string
		vips                  []netip.Addr
	}{
		{"addresses", "{" + ref + ", vip: {endpointRef: {name: api}, mode: l2}}", kubetest.EndpointDoc("api", "{addresses: [192.168.1.10], "+ports+"}"),
			"https://192.168.1.10:6443", addr},
		{"a host", "{" + ref + ", vip: {endpointRef: {name: api}, mode: l2}}", kubetest.EndpointDoc("api", "{host: k8s.example.com, addresses: [192.168.1.10], "+ports+"}"),
			"https://k8s.example.com:6443", addr},
		{"no VIP", "{" + ref + "}", kubetest.EndpointDoc("api", "{addresses: [192.168.1.10], "+ports+"}"),
			"https://192.168.1.10:6443", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := clusterOf(t, tc.spec, tc.endpoints)
			if err != nil {
				t.Fatal(err)
			}
			if c.Endpoint != tc.url || fmt.Sprint(c.EndpointAddresses) != fmt.Sprint(addr) || fmt.Sprint(c.VIP.Addresses) != fmt.Sprint(tc.vips) || c.VIP.Mode != "l2" || c.EndpointChalkdPort != 50000 {
				t.Errorf("cluster: endpoint %s, addresses %v, chalkd port %d, VIP %+v", c.Endpoint, c.EndpointAddresses, c.EndpointChalkdPort, c.VIP)
			}
		})
	}
}

// A reference may have null as its port, as in the option's default.
func TestEndpointRefWithANullPort(t *testing.T) {
	c, err := clusterOf(t, "{vip: {endpointRef: {name: api, port: null}}}", "")
	if err != nil || len(c.VIP.Addresses) != 1 {
		t.Errorf("VIP %v, %v", c.VIP.Addresses, err)
	}
}

// An Endpoint must have addresses, because the VIP, renewal and the checks connect to them. The
// Endpoint's kind refuses one with only a host.
func TestEndpointWithoutAddressesIsRefused(t *testing.T) {
	yaml := minimal + kubetest.ClusterDoc("default", "{endpoint: {endpointRef: {name: api, port: apiserver}}}") +
		kubetest.NodeDoc("default", "{type: worker}") + kubetest.EndpointDoc("api", "{host: k8s.example.com, ports: [{name: apiserver, port: 6443}]}")
	_, err := config.NewSet(parseDocs(t, yaml), allSchemas(t))
	if err == nil || !strings.Contains(err.Error(), `Endpoint "api"`) || !strings.Contains(err.Error(), "addresses") {
		t.Errorf("err = %v, want the Endpoint refused for its missing addresses", err)
	}
}

// The API server's endpoint must have the port that the API server listens on.
func TestClusterEndpointMustNameAPort(t *testing.T) {
	_, err := clusterOf(t, "{endpoint: {endpointRef: {name: api}}}", kubetest.EndpointDoc("api", kubetest.APIEndpoint))
	want := `Cluster "default": spec.endpoint names no port of Endpoint api; name the API server's port`
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// If the VIP uses another Endpoint, it must still include the endpoint's first address.
func TestVIPOfAnotherEndpoint(t *testing.T) {
	_, err := clusterOf(t, "{vip: {endpointRef: {name: vip}}}", kubetest.EndpointDoc("vip", "{addresses: [10.0.0.20]}"))
	want := `Cluster "default": vip: the endpoint 10.0.0.10 is none of the virtual addresses`
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// The VIP's interface comes from the Node. A worker leaves it null, because it never has the VIP.
func TestClusterTakesGivenDNSAndVIPInterface(t *testing.T) {
	s, err := config.NewSet(parseDocs(t, minimal+
		kubetest.ClusterDoc("k", `{dnsIPs: {ipv4: 10.96.0.53}, vip: {endpointRef: {name: api}}}`)+
		kubetest.NodeDoc("cp", "{type: controlplane, vip: {interface: lan0}}")), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	c, err := Cluster(s.Documents(), testImage)
	if err != nil {
		t.Fatal(err)
	}
	if c.DNSIPs.IPv4 != netip.MustParseAddr("10.96.0.53") || c.VIP.Interface != "lan0" || c.VIP.Mode != "l2" {
		t.Errorf("cluster = %+v", c)
	}
	want := `Node "default": vip.interface: only control planes hold the VIP; leave it null on a worker`
	if _, err := Cluster(kubernetesNodeSet(t, `{vip: {endpointRef: {name: api}}}`, "vip: {interface: lan0}", "").Documents(), testImage); err == nil || err.Error() != want {
		t.Errorf("a worker's VIP interface: err = %v, want %q", err, want)
	}
}

// Errors include the document with the setting.
func TestClusterNamesTheDocument(t *testing.T) {
	endpoint := minimal + kubetest.NodeDoc("default", "{type: worker}") +
		kubetest.ClusterDoc("k", "{endpoint: {endpointRef: {name: api}}}") + kubetest.EndpointDoc("api", kubetest.APIEndpoint)
	s, err := config.NewSet(parseDocs(t, endpoint), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Cluster(s.Documents(), testImage); err == nil || !strings.HasPrefix(err.Error(), `Cluster "k": spec.endpoint`) {
		t.Errorf("endpoint: err = %v", err)
	}
	s = kubernetesSet(t, "{}", flannelDoc("flannel", "{mtu: 600}"))
	if _, err := Cluster(s.Documents(), testImage); err == nil || !strings.HasPrefix(err.Error(), `Flannel "flannel": flannel: the MTU 600`) {
		t.Errorf("mtu: err = %v", err)
	}
	// The VXLAN sources are in the Flannel document and are checked against the Cluster document's
	// families and ranges.
	s = kubernetesSet(t, "{}", flannelDoc("flannel", "{vxlanSourceSubnets: [10.244.0.0/24]}"))
	if _, err := Cluster(s.Documents(), testImage); err == nil || err.Error() != `Flannel "flannel": vxlanSourceSubnets: 10.244.0.0/24 overlaps podCIDRs.ipv4 10.244.0.0/16` {
		t.Errorf("vxlanSourceSubnets: err = %v", err)
	}
}

// The apiVersion of an Addon object must be written the way Kubernetes writes it. Kubernetes reads
// /v1 as v1, but other code does not expect that spelling.
func TestAddonObjectsRefuseOddAPIVersions(t *testing.T) {
	addon := func(apiVersion string) *config.Set {
		return kubernetesSet(t, "{}", "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Addon\nmetadata: {name: m}\n"+
			`spec: {objects: [{apiVersion: "`+apiVersion+`", kind: Secret, metadata: {name: s}, data: {k: dg==}}]}`+"\n")
	}
	for apiVersion, want := range map[string]string{
		"/v1":       `Addon "m": objects[0].apiVersion: write "/v1" as "v1"`,
		"a/b/v1":    `Addon "m": objects[0].apiVersion: unexpected GroupVersion string: a/b/v1`,
		"apps/v1":   "",
		"v1":        "",
		"x.io/v1b1": "",
	} {
		_, err := AddonObjects(addon(apiVersion).Documents())
		if (want == "" && err != nil) || (want != "" && (err == nil || err.Error() != want)) {
			t.Errorf("apiVersion %s: err = %v, want %q", apiVersion, err, want)
		}
	}
}

// Numbers in Addon objects stay as written, so that the same digits are applied.
func TestAddonObjectsKeepNumbers(t *testing.T) {
	s := kubernetesSet(t, "{}", "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Addon\nmetadata: {name: m}\n"+
		"spec: {objects: [{apiVersion: v1, kind: ConfigMap, metadata: {name: c}, data: {}, big: 9007199254740993, f: 1.5}]}\n")
	objects, err := AddonObjects(s.Documents())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(objects[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"big":9007199254740993`) || !strings.Contains(string(data), `"f":1.5`) {
		t.Errorf("object = %s", data)
	}
}

// The cluster's endpoint is that of the Endpoint referenced by its Cluster document.
func TestClusterTakesItsEndpoint(t *testing.T) {
	s, err := config.NewSet(parseDocs(t, minimal+kubetest.NodeDoc("default", "{type: worker}")+
		kubetest.ClusterDoc("k", "{endpoint: {endpointRef: {name: api, port: apiserver}}}")+
		kubetest.EndpointDoc("api", "{host: api.lab, addresses: [10.0.0.10], ports: [{name: apiserver, port: 6443}]}")), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Cluster(s.Documents(), testImage); err != nil || c.Endpoint != "https://api.lab:6443" {
		t.Errorf("endpoint = %q, %v", c.Endpoint, err)
	}
}

// The schema requires the endpoint of a Cluster document.
func TestClusterWithoutEndpointIsInvalid(t *testing.T) {
	docs := parseDocs(t, minimal+kubetest.NodeDoc("default", "{type: worker}")+
		"---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Cluster\nmetadata: {name: k}\nspec: {}\n")
	if _, err := config.NewSet(docs, allSchemas(t)); err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("err = %v, want one naming the endpoint", err)
	}
}

// VXLAN source ranges belong in the Flannel document, so the Cluster document refuses them.
func TestClusterWithVXLANSourcesIsInvalid(t *testing.T) {
	docs := parseDocs(t, minimal+kubetest.NodeDoc("default", "{type: worker}")+kubetest.ClusterDoc("default", "{vxlanSourceSubnets: [10.0.0.0/24]}"))
	if _, err := config.NewSet(docs, allSchemas(t)); err == nil || !strings.Contains(err.Error(), "vxlanSourceSubnets") {
		t.Fatalf("err = %v, want one naming vxlanSourceSubnets", err)
	}
}

// The schemas refuse an address or a range that does not parse, in any family, before the cluster
// is built. The error of the formats ip and cidr includes the field.
func TestKubernetesAddressFormats(t *testing.T) {
	const notCIDR = "is not valid cidr: an address range is an address, a slash and a prefix length of at most 32 for IPv4 or 128 for IPv6"
	const notIP = "is not valid ip: an address is an IPv4 address of four numbers from 0 to 255 without leading zeros, or an IPv6 address without a zone"
	worker := kubetest.NodeDoc("w", "{type: worker}")
	for name, tc := range map[string]struct {
		yaml, want string
	}{
		"pod range": {minimal + worker + kubetest.ClusterDoc("k", "{podCIDRs: {ipv4: 10.244.0.0}}"),
			`Cluster "k": - at '/spec/podCIDRs/ipv4': '10.244.0.0' ` + notCIDR},
		"service range of an unused family": {minimal + worker + kubetest.ClusterDoc("k", `{serviceCIDRs: {ipv6: "fd00:2::1"}}`),
			`Cluster "k": - at '/spec/serviceCIDRs/ipv6': 'fd00:2::1' ` + notCIDR},
		"DNS address": {minimal + worker + kubetest.ClusterDoc("k", "{dnsIPs: {ipv4: dns}}"),
			`Cluster "k": - at '/spec/dnsIPs/ipv4': 'dns' ` + notIP},
		"endpoint address": {minimal + worker + kubetest.ClusterDoc("k", "{endpoint: {endpointRef: {name: api, port: apiserver}}}") + kubetest.EndpointDoc("api", "{addresses: [10.0.0.10/32]}"),
			`Endpoint "api": - at '/spec/addresses/0': '10.0.0.10/32' ` + notIP},
		"VXLAN source": {minimal + worker + kubetest.ClusterDoc("k", "{}") + flannelDoc("f", "{vxlanSourceSubnets: [10.0.0.0]}"),
			`Flannel "f": - at '/spec/vxlanSourceSubnets/0': '10.0.0.0' ` + notCIDR},
		"node address": {minimal + kubetest.ClusterDoc("k", "{}") + kubetest.NodeDoc("w", "{type: worker, nodeIP: {addresses: [nope]}}"),
			`Node "w": - at '/spec/nodeIP/addresses/0': 'nope' ` + notIP},
		"node address with a zone": {minimal + kubetest.ClusterDoc("k", "{}") + kubetest.NodeDoc("w", `{type: worker, nodeIP: {addresses: ["fe80::1%eth0"]}}`),
			`Node "w": - at '/spec/nodeIP/addresses/0': 'fe80::1%eth0' ` + notIP},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := config.NewSet(parseDocs(t, tc.yaml), allSchemas(t)); err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// Documents that were not checked by a schema, such as those of a test, fail to decode if a range
// does not parse. No cluster is built from them.
func TestClusterOfUncheckedDocuments(t *testing.T) {
	docs := config.Documents(parseDocs(t, minimal+kubetest.NodeDoc("w", "{type: worker}")+kubetest.ClusterDoc("k", "{podCIDRs: {ipv4: 10.244.0.0}}")))
	if _, err := Cluster(docs, testImage); err == nil || err.Error() != `Cluster "k": netip.ParsePrefix("10.244.0.0"): no '/'` {
		t.Fatalf("err = %v", err)
	}
}

// The schema refuses an images block with a missing image, a reference it cannot parse, and a
// reference to a Kubernetes component without a version tag.
func TestClusterImagesRefusedBySchema(t *testing.T) {
	const digest = "@sha256:e190f914a6cc21cab9268485d1ae7282fdeab1315ac64b668aa42d732fd1061d"
	for name, tc := range map[string]struct {
		changes map[string]string
		want    string
	}{
		"no pause":                  {map[string]string{"pause": ""}, "missing property 'pause'"},
		"no flannel":                {map[string]string{"flannel": ""}, "missing property 'flannel'"},
		"no kube-proxy":             {map[string]string{"proxy": ""}, "missing property 'proxy'"},
		"API server by digest only": {map[string]string{"apiServer": "registry.k8s.io/kube-apiserver" + digest}, "is not valid versioned-image-reference"},
		"proxy without a version":   {map[string]string{"proxy": "registry.k8s.io/kube-proxy:latest"}, "is not valid versioned-image-reference"},
		"flannel without registry":  {map[string]string{"flannel": "flannel:v0.28.9"}, "'flannel:v0.28.9' is not valid image-reference"},
	} {
		t.Run(name, func(t *testing.T) {
			yaml := minimal + kubetest.ClusterDoc("k", "{images: "+kubetest.DocumentImagesWith(t, tc.changes)+"}") + kubetest.NodeDoc("w", "{type: worker}")
			if _, err := config.NewSet(parseDocs(t, yaml), allSchemas(t)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

// The pod sandbox's image comes from the Cluster document. A node without that document has none.
func TestSandboxImage(t *testing.T) {
	if got, err := SandboxImage(kubernetesSet(t, "{}", "").Documents()); err != nil || got != kubetest.DocumentImages["pause"] {
		t.Errorf("SandboxImage() = %q, %v, want %q", got, err, kubetest.DocumentImages["pause"])
	}
	s, err := config.NewSet(parseDocs(t, minimal), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := SandboxImage(s.Documents()); err != nil || got != "" {
		t.Errorf("without a Cluster: SandboxImage() = %q, %v, want none", got, err)
	}
}

// The Cluster's integer fields decode from every spelling the config allows.
func TestClusterTakesIntegerSpellings(t *testing.T) {
	s := kubernetesSet(t, "{nodeCIDRMaskSizes: {ipv4: 2.4e1}}", flannelDoc("default", "{mtu: 1450.0}"))
	c, err := Cluster(s.Documents(), testImage)
	if err != nil {
		t.Fatal(err)
	}
	if c.Flannel == nil || c.Flannel.MTU != 1450 || c.NodeCIDRMaskSizes.IPv4 != 24 {
		t.Errorf("cluster = %+v, flannel = %+v", c, c.Flannel)
	}
}

// The longest lifetime of a service-account token comes from the Cluster document and is included
// in the cluster file. The Cluster kind's default applies without a Cluster document or without the
// field, which can be missing in a document of the cluster file.
func TestMaxTokenExpiration(t *testing.T) {
	s := kubernetesSet(t, "{serviceAccount: {maxTokenExpirationSeconds: 86400}}", "")
	if got, err := MaxTokenExpiration(s.Documents()); err != nil || got != 24*time.Hour {
		t.Errorf("MaxTokenExpiration() = %v, %v, want 24h", got, err)
	}
	c, err := Cluster(s.Documents(), testImage)
	if err != nil || c.ServiceAccount.MaxTokenExpirationSeconds != 86400 {
		t.Errorf("Cluster() = %+v, %v, want the cap of 86400 seconds", c.ServiceAccount, err)
	}
	// The set's documents have the schema's default, which must equal the one in Go.
	if got, err := MaxTokenExpiration(kubernetesSet(t, "{}", "").Documents()); err != nil || got != kubernetes.DefaultMaxTokenExpiration {
		t.Errorf("by default: MaxTokenExpiration() = %v, %v, want %v", got, err, kubernetes.DefaultMaxTokenExpiration)
	}
	for name, yaml := range map[string]string{"without a Cluster": minimal, "without the field": minimal + kubetest.ClusterDoc("default", "{}")} {
		if got, err := MaxTokenExpiration(parseDocs(t, yaml)); err != nil || got != kubernetes.DefaultMaxTokenExpiration {
			t.Errorf("%s: MaxTokenExpiration() = %v, %v, want %v", name, got, err, kubernetes.DefaultMaxTokenExpiration)
		}
	}
	if _, err := MaxTokenExpiration(parseDocs(t, minimal+kubetest.ClusterDoc("default", "{serviceAccount: {maxTokenExpirationSeconds: 1h}}"))); err == nil {
		t.Error("MaxTokenExpiration() read a lifetime that is no number of seconds")
	}
	two := minimal + kubetest.ClusterDoc("a", "{}") + kubetest.ClusterDoc("b", "{serviceAccount: {maxTokenExpirationSeconds: 86400}}")
	if _, err := MaxTokenExpiration(parseDocs(t, two)); err == nil {
		t.Error("MaxTokenExpiration() read one of two Cluster documents")
	}
}
