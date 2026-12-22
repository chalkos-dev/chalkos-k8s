package translate

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/golden"
	"github.com/chalkos-dev/chalkos/pkg/schema"
)

const minimal = `
apiVersion: storage.chalkos.dev/v1alpha1
kind: SystemDisk
metadata: {name: system}
spec: {disk: {path: /dev/vda}}
`

// schemasFixture has the schemas of the newest release's KVM image. The check schemas-fixture fails
// if they differ from the image's.
const schemasFixture = "../../../test/fixtures/schemas"

// allSchemas returns the schemas of the image's kinds, both chalkos's and the k8s flavor's.
func allSchemas(t *testing.T) *schema.Schemas {
	t.Helper()
	s, err := schema.LoadSchemas(schemasFixture)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func homelabSet(t *testing.T, node string) *config.Set {
	t.Helper()
	f, err := os.Open("../../../test/fixtures/homelab/" + node + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	docs, err := config.Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	s, err := config.NewSet(docs, allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// nodeOn returns the Kubernetes settings of the node called name on an image with the facts
// testImage. It first builds the cluster from the set's documents and then the node's settings.
func nodeOn(s *config.Set, name string) (kubernetes.NodeSettings, error) {
	c, err := Cluster(s.Documents(), testImage)
	if err != nil {
		return kubernetes.NodeSettings{}, fmt.Errorf("the Kubernetes cluster the documents give: %w", err)
	}
	return Node(s.Documents(), name, c)
}

// The documents of the homelab's nodes result in the settings in testdata/homelab-<node>-node.json.
func TestHomelabNodes(t *testing.T) {
	for _, node := range []string{"cp1", "w1"} {
		t.Run(node, func(t *testing.T) {
			got, err := nodeOn(homelabSet(t, node), node)
			if err != nil {
				t.Fatal(err)
			}
			golden.Check(t, "testdata/homelab-"+node+"-node.json", golden.JSON(t, got))
		})
	}
}

func TestNodeRejects(t *testing.T) {
	noCluster := minimal + kubetest.NodeDoc("default", "{type: worker}")
	noNode := minimal + kubetest.ClusterDoc("default", "{}")
	for name, tc := range map[string]struct{ yaml, want string }{
		"no Cluster": {noCluster, "no Cluster"},
		"no Node":    {noNode, "no Node"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := config.NewSet(parseDocs(t, tc.yaml), allSchemas(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := nodeOn(s, "n1"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

func TestKubeletChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		node, want string
		families   []string
	}{
		"refused label":            {`labels: {kubernetes.io/role: x}`, "kubernetes.io/role", nil},
		"label value with a space": {`labels: {example.com/x: "a --read-only-port=10255"}`, `Node: label "example.com/x": value "a --read-only-port=10255": a valid label must be`, nil},
		"label value with a slash": {`labels: {example.com/x: a/b}`, `Node: label "example.com/x": value "a/b"`, nil},
		"long label value":         {`labels: {example.com/x: ` + strings.Repeat("a", 64) + `}`, "must be no more than 63 bytes", nil},
		"invalid label key":        {`labels: {"a b": x}`, `Node: label "a b": key: name part must consist of`, nil},
		"invalid taint key":        {`taints: [{key: "a,b", effect: NoSchedule}]`, `Node: taint "a,b": key: name part must consist of`, nil},
		"invalid taint value":      {`taints: [{key: dedicated, value: "a b", effect: NoSchedule}]`, `Node: taint "dedicated": value "a b": a valid label must be`, nil},
		"two of a family":          {`nodeIP: {addresses: [10.0.0.1, 10.0.0.2]}`, "more than one ipv4", nil},
		"bad subnet":               {`nodeIP: {validSubnets: [nope]}`, `Node: nodeIP: validSubnets: "nope"`, nil},
		"family the cluster lacks": {`nodeIP: {addresses: [10.0.0.1]}`, "an ipv4 address", []string{"ipv6"}},
		"family without address":   {`nodeIP: {addresses: [], validSubnets: ["10.0.0.0/24"]}`, "Node: no ipv6 address in nodeIP.addresses, and no ipv6 subnet in the nodeIP.validSubnets that apply, so the node cannot pick its ipv6 address", []string{"ipv4", "ipv6"}},
	} {
		t.Run(name, func(t *testing.T) {
			spec := "{}"
			if tc.families != nil {
				spec = "{ipFamilies: [" + strings.Join(tc.families, ", ") + "]}"
			}
			s := kubernetesNodeSet(t, spec, tc.node, "")
			_, err := nodeOn(s, "n1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

func TestNodeErrorsReadLikeNix(t *testing.T) {
	s := kubernetesNodeSet(t, "{ipFamilies: [ipv6]}", "nodeIP: {addresses: [10.0.0.1, 10.0.0.2, 10.0.0.3]}", "")
	_, err := nodeOn(s, "n1")
	want := "invalid Kubernetes settings:\n" +
		"- Node: nodeIP.addresses: more than one ipv4 address; give at most one per family\n" +
		"- Node: nodeIP.addresses: an ipv4 address, but the cluster's ipFamilies are [ ipv6 ]"
	if err == nil || err.Error() != want {
		t.Fatalf("err =\n%v\nwant\n%s", err, want)
	}
}

func TestDefaultNodeIPsTakeTheFirstStaticAddressOfEachFamily(t *testing.T) {
	networks := `---
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-a}
spec:
  network: {address: [fd00::1/64, 10.0.0.1/24, 10.0.0.2/24]}
---
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 20-b}
spec:
  network: {address: [fd00::2/64]}
`
	s := kubernetesSet(t, "{ipFamilies: [ipv6, ipv4]}", networks)
	id, err := nodeOn(s, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := id.NodeIPs, []string{"fd00::1", "10.0.0.1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("nodeIPs = %v, want %v", got, want)
	}
	// If subnets apply, the node picks the addresses of all families at boot.
	s = kubernetesSet(t, `{nodeIP: {validSubnets: ["10.0.0.0/8"]}}`, networks)
	if id, err = nodeOn(s, "n1"); err != nil {
		t.Fatal(err)
	}
	if got := id.NodeIPs; got == nil || len(got) != 0 {
		t.Errorf("nodeIPs = %#v, want []", got)
	}
}

func TestSwapVolumeOnKubernetesNodeFails(t *testing.T) {
	s := kubernetesSet(t, "{}", "---\napiVersion: storage.chalkos.dev/v1alpha1\nkind: Volume\nmetadata: {name: swap}\nspec: {size: 4G, format: swap}\n")
	if _, err := nodeOn(s, "n1"); err == nil || !strings.Contains(err.Error(), "swap") {
		t.Fatalf("err = %v", err)
	}
}

func TestEmptyNodeUsesDefaults(t *testing.T) {
	s := kubernetesSet(t, "{}", "")
	k, err := nodeOn(s, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if k.Hostname != "" || k.NodeName != "n1" || k.Labels == nil || k.Taints == nil || k.Addresses == nil {
		t.Errorf("settings = %+v", k)
	}
}

// TestKubeletLabels checks that labels the kubelet may not set on its own node are refused. These
// are labels in the kubernetes.io and k8s.io namespaces outside its allowlist. All other labels are
// accepted.
func TestKubeletLabels(t *testing.T) {
	label := func(key string) error {
		s := kubernetesNodeSet(t, "{}", "labels: {\""+key+"\": x}", "")
		_, err := nodeOn(s, "n1")
		return err
	}
	for _, key := range []string{
		"kubernetes.io/role",
		"node-role.kubernetes.io/control-plane",
		"beta.kubernetes.io/fluentd",
		"k8s.io/team",
		"storage.k8s.io/class",
	} {
		if err := label(key); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("label %s: err = %v, want a refusal naming it", key, err)
		}
	}
	for _, key := range []string{
		"kubernetes.io/hostname",
		"kubernetes.io/arch",
		"kubernetes.io/os",
		"beta.kubernetes.io/arch",
		"beta.kubernetes.io/os",
		"beta.kubernetes.io/instance-type",
		"failure-domain.beta.kubernetes.io/region",
		"failure-domain.beta.kubernetes.io/zone",
		"topology.kubernetes.io/region",
		"topology.kubernetes.io/zone",
		"node.kubernetes.io/instance-type",
		"node.kubernetes.io/storage",
		"kubelet.kubernetes.io/pool",
		"a.node.kubernetes.io/b",
		"a.kubelet.kubernetes.io/b",
		"example.com/team",
		"team",
	} {
		if err := label(key); err != nil {
			t.Errorf("label %s: %v", key, err)
		}
	}
}

// TestNodeValidSubnets checks that a Node's own nodeIP.validSubnets are in its settings, and that
// the node then picks every address at boot. They replace all of the Cluster's subnets. With an
// empty list the node uses its static addresses and ignores the cluster's subnets.
func TestNodeValidSubnets(t *testing.T) {
	const network = "---\napiVersion: networkd.chalkos.dev/v1alpha1\nkind: Network\nmetadata: {name: 10-a}\nspec: {network: {address: [10.0.0.5/24]}}\n"
	for name, tc := range map[string]struct {
		cluster, node    string
		nodeIPs, subnets []string
	}{
		"own subnets":          {"{}", `nodeIP: {validSubnets: ["192.168.100.0/24"]}`, []string{}, []string{"192.168.100.0/24"}},
		"empty over cluster's": {`{nodeIP: {validSubnets: ["10.0.0.0/8", "!10.0.0.10/32"]}}`, `nodeIP: {validSubnets: []}`, []string{"10.0.0.5"}, []string{}},
		"own over cluster's":   {`{nodeIP: {validSubnets: ["10.0.0.0/8"]}}`, `nodeIP: {validSubnets: ["192.168.100.0/24"]}`, []string{}, []string{"192.168.100.0/24"}},
	} {
		t.Run(name, func(t *testing.T) {
			id, err := nodeOn(kubernetesNodeSet(t, tc.cluster, tc.node, network), "n1")
			if err != nil {
				t.Fatal(err)
			}
			if k := id; !reflect.DeepEqual(k.NodeIPs, tc.nodeIPs) || !reflect.DeepEqual(k.ValidSubnets, tc.subnets) {
				t.Errorf("nodeIPs = %#v, validSubnets = %#v, want %#v and %#v", k.NodeIPs, k.ValidSubnets, tc.nodeIPs, tc.subnets)
			}
		})
	}
}

// TestVXLANSourcesHoldTheNodesAddresses checks that a node is refused if its addresses may be
// outside the ranges from which the other nodes accept VXLAN. This applies to fixed addresses and
// to those picked from subnets.
func TestVXLANSourcesHoldTheNodesAddresses(t *testing.T) {
	const network = "---\napiVersion: networkd.chalkos.dev/v1alpha1\nkind: Network\nmetadata: {name: 10-a}\nspec: {network: {address: [192.168.100.5/24, \"fd00:100::5/64\"]}}\n"
	sources := flannelDoc("default", `{vxlanSourceSubnets: ["192.168.0.0/16", "fd00:100::/64"]}`)
	const dual = "{ipFamilies: [ipv4, ipv6]}"
	for name, tc := range map[string]struct {
		cluster, node, flannel string
		nodeIPs                []string
		refused                string
	}{
		"static inside":  {dual, "", sources, []string{"192.168.100.5", "fd00:100::5"}, ""},
		"fixed outside":  {dual, `nodeIP: {addresses: [10.0.0.5]}`, sources, nil, "10.0.0.5 is outside vxlanSourceSubnets"},
		"subnets inside": {dual, `nodeIP: {validSubnets: ["192.168.100.0/24", "fd00:100::/64"]}`, sources, []string{}, ""},
		"subnet outside": {dual, `nodeIP: {validSubnets: ["192.168.0.0/15", "fd00:100::/64"]}`, sources, nil, "picks its address from 192.168.0.0/15"},
		// Excluded subnets may be outside the ranges.
		"exclusion outside":      {dual, `nodeIP: {validSubnets: ["192.168.100.0/24", "fd00:100::/64", "!10.0.0.0/8"]}`, sources, []string{}, ""},
		"cluster subnet outside": {`{ipFamilies: [ipv4, ipv6], nodeIP: {validSubnets: ["10.0.0.0/8"]}}`, "", sources, nil, "picks its address from 10.0.0.0/8"},
		"without sources":        {"{}", `nodeIP: {addresses: [10.0.0.5]}`, "", []string{"10.0.0.5"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			id, err := nodeOn(kubernetesNodeSet(t, tc.cluster, tc.node, network+tc.flannel), "n1")
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("err = %v, want one mentioning %q", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := id.NodeIPs; !reflect.DeepEqual(got, tc.nodeIPs) {
				t.Errorf("nodeIPs = %#v, want %#v", got, tc.nodeIPs)
			}
		})
	}
}

// TestNodeTakesTheNodesName checks that the Kubernetes node's name is the name passed to Node,
// which is also in its node certificate. The Node document's name is not used. The hostname comes
// from the Host. Without a Host it is empty, and the node's name is used as the hostname.
func TestNodeTakesTheNodesName(t *testing.T) {
	kube := minimal + kubetest.NodeDoc("doc", "{type: worker}") + kubetest.ClusterDoc("default", "{}")
	s, err := config.NewSet(parseDocs(t, kube), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	k, err := nodeOn(s, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if k.Hostname != "" || k.NodeName != "n1" {
		t.Errorf("hostname = %q, node name = %q, want none and n1", k.Hostname, k.NodeName)
	}
	s, err = config.NewSet(parseDocs(t, kube+hostDoc("host1")), allSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	if k, err = nodeOn(s, "n1"); err != nil {
		t.Fatal(err)
	}
	if k.Hostname != "host1" || k.NodeName != "n1" {
		t.Errorf("hostname = %q, node name = %q, want host1 and n1", k.Hostname, k.NodeName)
	}
	if _, err := nodeOn(s, ""); err == nil || !strings.Contains(err.Error(), "no name") {
		t.Errorf("err = %v, want a refusal of a node without a name", err)
	}
}

// hostDoc returns a Host document with the hostname, given as YAML.
func hostDoc(hostname string) string {
	return "---\napiVersion: chalkos.dev/v1alpha1\nkind: Host\nmetadata: {name: default}\nspec: {hostname: " + hostname + "}\n"
}

// TestNodeProviderID checks that a Node's providerID is in its settings, and that it is empty for a
// Node without one.
func TestNodeProviderID(t *testing.T) {
	for node, want := range map[string]string{"providerID: kubevirt://w1": "kubevirt://w1", "": ""} {
		id, err := nodeOn(kubernetesNodeSet(t, "{}", node, ""), "n1")
		if err != nil {
			t.Fatal(err)
		}
		if got := id.ProviderID; got != want {
			t.Errorf("%q: providerID = %q, want %q", node, got, want)
		}
	}
}

// TestNodeProviderIDIsOneKubeletArgument checks that a providerID with whitespace, a quote, a
// control character or a backslash is refused. It would split --provider-id into several arguments
// or lose its quotes or backslashes.
func TestNodeProviderIDIsOneKubeletArgument(t *testing.T) {
	for name, id := range map[string]string{
		"space":             `"kubevirt://w1 --kubeconfig=/nonexistent"`,
		"tab":               `"kubevirt://w1\t"`,
		"newline":           `"kubevirt://w1\nX=1"`,
		"control character": `"kubevirt://w1\x1b"`,
		"backslash":         `"kubevirt://w1\\x"`,
		"single quote":      `"kubevirt://w1'x"`,
		"double quote":      `"kubevirt://w1\"x"`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := nodeOn(kubernetesNodeSet(t, "{}", "providerID: "+id, ""), "n1")
			if err == nil || !strings.Contains(err.Error(), "Node: providerID ") || !strings.Contains(err.Error(), "cannot hold whitespace, quotes, control characters or backslashes") {
				t.Fatalf("err = %v, want the provider ID refused", err)
			}
		})
	}
}

// Labels and taints that the kubelet can parse are kept as given, including prefixed keys and empty
// values.
func TestValidLabelsAndTaints(t *testing.T) {
	s := kubernetesNodeSet(t, "{}", `labels: {example.com/team: a-b_c.d, zone: ""}, `+
		`taints: [{key: example.com/dedicated, value: db, effect: NoExecute}, {key: spot, effect: PreferNoSchedule}]`, "")
	got, err := nodeOn(s, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"example.com/team": "a-b_c.d", "zone": ""}; !reflect.DeepEqual(got.Labels, want) {
		t.Errorf("labels = %v, want %v", got.Labels, want)
	}
	want := []kubernetes.Taint{{Key: "example.com/dedicated", Value: "db", Effect: "NoExecute"}, {Key: "spot", Effect: "PreferNoSchedule"}}
	if !reflect.DeepEqual(got.Taints, want) {
		t.Errorf("taints = %v, want %v", got.Taints, want)
	}
}
