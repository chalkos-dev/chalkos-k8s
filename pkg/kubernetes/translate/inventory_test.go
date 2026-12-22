package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/kubetest"
	"github.com/chalkos-dev/chalkos/pkg/config"
)

// parseDocs parses the YAML documents of a node's files.
func parseDocs(t *testing.T, yaml string) []config.Document {
	t.Helper()
	docs, err := config.Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

// endpointDoc returns a Cluster document with the name and only an endpoint, the port apiserver of
// the Endpoint api. It also returns that Endpoint, with the address and port 6443.
func endpointDoc(name, address string) string {
	return "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Cluster\nmetadata: {name: " + name + "}\nspec: {endpoint: {endpointRef: {name: api, port: apiserver}}}\n" +
		kubetest.EndpointDoc("api", "{addresses: ["+address+"], ports: [{name: apiserver, port: 6443}]}")
}

// plainHost is a Host document with the hostname n1.lab.
const plainHost = "---\napiVersion: chalkos.dev/v1alpha1\nkind: Host\nmetadata: {name: default}\nspec: {hostname: n1.lab}\n"

// addonDoc is an Addon document without objects.
const addonDoc = "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Addon\nmetadata: {name: monitoring}\nspec: {objects: []}\n"

func kindsOf(docs []config.Document) []string {
	var out []string
	for _, d := range docs {
		out = append(out, d.Kind+"/"+d.Name)
	}
	return out
}

// TestNodeType checks that the type comes from the Kubernetes Node document.
func TestNodeType(t *testing.T) {
	for name, tc := range map[string]struct{ docs, want string }{
		"a control plane": {plainHost + kubetest.NodeDoc("default", "{type: controlplane}"), "controlplane"},
		"a worker":        {kubetest.NodeDoc("default", "{type: worker}") + plainHost, "worker"},
		"a Host alone":    {plainHost, ""},
		"no documents":    {"", ""},
	} {
		if got := NodeType(parseDocs(t, tc.docs)); got != tc.want {
			t.Errorf("%s: NodeType = %q, want %q", name, got, tc.want)
		}
	}
}

// TestNodeDocuments checks that only control planes get the Addon documents. Workers and nodes
// without a Kubernetes Node do not. The Node's name does not matter.
func TestNodeDocuments(t *testing.T) {
	for name, tc := range map[string]struct {
		docs string
		want []string
	}{
		"a control plane": {endpointDoc("default", "10.0.0.11") + addonDoc + kubetest.NodeDoc("cp2", "{type: controlplane}"),
			[]string{"Cluster/default", "Endpoint/api", "Addon/monitoring", "Node/cp2"}},
		"a worker": {endpointDoc("default", "10.0.0.11") + addonDoc + kubetest.NodeDoc("default", "{type: worker}") + plainHost,
			[]string{"Cluster/default", "Endpoint/api", "Node/default", "Host/default"}},
		"no Node": {addonDoc + plainHost, []string{"Host/default"}},
	} {
		if got := kindsOf(NodeDocuments(parseDocs(t, tc.docs))); !slices.Equal(got, tc.want) {
			t.Errorf("%s: NodeDocuments = %q, want %q", name, got, tc.want)
		}
	}
}

// TestEndpoint checks that the endpoint comes from the Cluster documents. All nodes with one must
// have the same Cluster spec, and the same Flannel spec or none. The documents' names do not
// matter, and nodes without a Cluster document are skipped. Nodes that differ and a node with two
// Cluster documents are refused. The message lists the nodes of each spec.
func TestEndpoint(t *testing.T) {
	const want = "https://10.0.0.11:6443"
	const addr = "10.0.0.11"
	for name, tc := range map[string]struct{ cp1, w1, err string }{
		"the same documents of other names": {
			endpointDoc("default", addr) + flannelDoc("default", "{mtu: 1400}"),
			endpointDoc("cluster", addr) + flannelDoc("flannel", "{mtu: 1400}"), ""},
		"a node without Kubernetes": {endpointDoc("default", addr) + flannelDoc("default", "{mtu: 1400}"), plainHost, ""},
		"another endpoint": {endpointDoc("default", addr), endpointDoc("default", "10.0.0.99"),
			`the nodes hold different Endpoint specs: spec.addresses[0] is "10.0.0.11" on cp1, "10.0.0.99" on w1; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs`},
		"the Endpoint on one node": {endpointDoc("default", addr), "---\napiVersion: k8s.chalkos.dev/v1alpha1\nkind: Cluster\nmetadata: {name: default}\nspec: {endpoint: {endpointRef: {name: api, port: apiserver}}}\n",
			`the nodes hold different Endpoint specs: one on cp1, none on w1; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs`},
		"another MTU": {
			endpointDoc("default", addr) + flannelDoc("default", "{mtu: 1400}"),
			endpointDoc("default", addr) + flannelDoc("default", "{mtu: 1450}"),
			"the nodes hold different Flannel specs: spec.mtu is 1400 on cp1, 1450 on w1; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs"},
		"a Flannel document on one node": {
			endpointDoc("default", addr),
			endpointDoc("default", addr) + flannelDoc("default", "null"),
			"the nodes hold different Flannel specs: none on cp1, one on w1; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs"},
		"a ClusterRegistry on one node": {
			endpointDoc("default", addr) + registryDoc(`{mirrors: [docker.io], endpoints: ["fd00::11"]}`),
			endpointDoc("default", addr),
			"the nodes hold different ClusterRegistry specs: one on cp1, none on w1; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs"},
		"two Cluster documents": {endpointDoc("default", addr), endpointDoc("a", addr) + endpointDoc("b", addr),
			"node w1: its files hold 2 Cluster documents, not one"},
	} {
		t.Run(name, func(t *testing.T) {
			docs := map[string][]config.Document{"cp1": parseDocs(t, tc.cp1), "w1": parseDocs(t, tc.w1)}
			endpoint, err := Endpoint([]string{"cp1", "w1"}, func(n string) ([]config.Document, error) { return docs[n], nil })
			switch {
			case tc.err == "" && (err != nil || endpoint != want):
				t.Errorf("endpoint = %q, %v", endpoint, err)
			case tc.err != "" && (err == nil || err.Error() != tc.err):
				t.Errorf("err = %v, want %q", err, tc.err)
			}
		})
	}
	// Without a Cluster document or without nodes there is no endpoint.
	for name, nodes := range map[string][]string{"no Cluster document": {"cp1", "w1"}, "no nodes": nil} {
		endpoint, err := Endpoint(nodes, func(string) ([]config.Document, error) { return parseDocs(t, plainHost), nil })
		if err != nil || endpoint != "" {
			t.Errorf("%s: endpoint = %q, %v", name, endpoint, err)
		}
	}
	// If a node's documents cannot be read, the check returns that error.
	if _, err := Endpoint([]string{"cp1"}, func(string) ([]config.Document, error) { return nil, fmt.Errorf("node cp1: broken") }); err == nil || err.Error() != "node cp1: broken" {
		t.Errorf("err = %v, want node cp1: broken", err)
	}
}

// TestEndpointNamesTheNodesOfEachSpec checks that the nodes of each spec are listed in the nodes'
// order, starting with the first node's spec.
func TestEndpointNamesTheNodesOfEachSpec(t *testing.T) {
	hosts := map[string]string{"cp1": "10", "cp2": "10", "w1": "20", "w2": "10", "w3": "30"}
	docs := map[string][]config.Document{}
	for name, host := range hosts {
		docs[name] = parseDocs(t, endpointDoc("default", "10.0.0."+host))
	}
	want := `the nodes hold different Endpoint specs: spec.addresses[0] is "10.0.0.10" on cp1, cp2 and w2, "10.0.0.20" on w1, "10.0.0.30" on w3; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs`
	_, err := Endpoint(slices.Sorted(maps.Keys(hosts)), func(n string) ([]config.Document, error) { return docs[n], nil })
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestAlikeNamesTheFirstDifference checks that the error has the first field that differs, with
// each value and its nodes. Fields are sorted by name and list items by index. A field that is
// missing in a spec is unset. The order of Flannel's vxlanSourceSubnets does not matter.
func TestAlikeNamesTheFirstDifference(t *testing.T) {
	parse := func(s string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	nodes := []string{"cp1", "cp2", "w1"}
	for name, tc := range map[string]struct {
		kind  string
		specs [3]string
		want  string
	}{
		"equal": {"Cluster", [3]string{`{"domain": "a"}`, `{"domain": "a"}`, `{"domain": "a"}`}, ""},
		"a field": {"Cluster", [3]string{`{"domain": "a"}`, `{"domain": "a"}`, `{"domain": "b"}`},
			`spec.domain is "a" on cp1 and cp2, "b" on w1`},
		"the first field by name": {"Cluster", [3]string{`{"domain": "a", "mode": "x"}`, `{"domain": "a", "mode": "x"}`, `{"domain": "b", "mode": "y"}`},
			`spec.domain is "a" on cp1 and cp2, "b" on w1`},
		"a nested field": {"Cluster", [3]string{`{"vip": {"addresses": ["10.0.0.10"], "mode": "l2"}}`, `{"vip": {"addresses": ["10.0.0.10"], "mode": "l2"}}`, `{"vip": {"addresses": ["10.0.0.20"], "mode": "l2"}}`},
			`spec.vip.addresses[0] is "10.0.0.10" on cp1 and cp2, "10.0.0.20" on w1`},
		"lists of other lengths": {"Cluster", [3]string{`{"ipFamilies": ["ipv4"]}`, `{"ipFamilies": ["ipv4", "ipv6"]}`, `{"ipFamilies": ["ipv4"]}`},
			`spec.ipFamilies is ["ipv4"] on cp1 and w1, ["ipv4","ipv6"] on cp2`},
		"a field one spec lacks": {"Cluster", [3]string{`{"domain": "cluster.local"}`, `{}`, `{}`},
			`spec.domain is "cluster.local" on cp1, unset on cp2 and w1`},
		"an object and a list that flatten alike": {"Cluster", [3]string{`{"a": {"0": 1}}`, `{"a": {"0": 1}}`, `{"a": [1]}`},
			`spec is {"a":{"0":1}} on cp1 and cp2, {"a":[1]} on w1`},
		"VXLAN sources in another order": {"Flannel", [3]string{`{"vxlanSourceSubnets": ["10.0.0.0/24", "fd00::/64"]}`, `{"vxlanSourceSubnets": ["fd00::/64", "10.0.0.0/24"]}`, `{"vxlanSourceSubnets": ["10.0.0.0/24", "fd00::/64"]}`}, ""},
		"other VXLAN sources": {"Flannel", [3]string{`{"vxlanSourceSubnets": ["10.0.0.0/24", "fd00::/64"]}`, `{"vxlanSourceSubnets": ["fd00::/64", "10.0.0.0/24"]}`, `{"vxlanSourceSubnets": ["10.0.1.0/24", "fd00::/64"]}`},
			`spec.vxlanSourceSubnets[0] is "10.0.0.0/24" on cp1 and cp2, "10.0.1.0/24" on w1`},
	} {
		t.Run(name, func(t *testing.T) {
			specs := map[string]map[string]any{}
			for i, n := range nodes {
				specs[n] = parse(tc.specs[i])
			}
			err := alike(tc.kind, nodes, func(n string) map[string]any { return specs[n] })
			want := ""
			if tc.want != "" {
				want = "the nodes hold different " + tc.kind + " specs: " + tc.want + "; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs"
			}
			if got := fmt.Sprint(err); (err == nil) != (want == "") || err != nil && got != want {
				t.Errorf("err = %v, want %q", err, want)
			}
		})
	}
}
