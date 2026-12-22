package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/clusterregistry"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// NodeType returns the spec.type of the Kubernetes Node document in docs, controlplane or worker,
// or "" without one.
func NodeType(docs []config.Document) string {
	kind := ""
	for _, d := range docs {
		if d.APIVersion == API && d.Kind == "Node" {
			node, _ := d.Object["spec"].(map[string]any)
			kind, _ = node["type"].(string)
		}
	}
	return kind
}

// NodeDocuments returns those of a node's documents that are sent to the node. A control plane gets
// all of them, any other node all except the Addon documents. Only control planes apply an Addon's
// objects to the cluster's API.
func NodeDocuments(docs []config.Document) []config.Document {
	if NodeType(docs) == kubernetes.KindControlPlane {
		return docs
	}
	var out []config.Document
	for _, d := range docs {
		if d.APIVersion != API || d.Kind != "Addon" {
			out = append(out, d)
		}
	}
	return out
}

// clusterKinds are the kinds that must be the same on every node of the cluster. Each node builds
// the cluster from its own documents, so different documents would result in different clusters.
// Every node pulls from the endpoints of the ClusterRegistry, and every control plane serves one of
// them.
var clusterKinds = []string{"Cluster", "Flannel", clusterregistry.Kind}

// Endpoint returns the API server URL that the nodes' Cluster documents share. It is resolved with
// the Endpoint document that they reference. It is "" if no node has a Cluster document or if that
// has no endpoint. documents returns a node's documents. Nodes without a Cluster document are
// skipped.
//
// The nodes must have the same Cluster, Flannel and ClusterRegistry specs, and the same specs of
// the Endpoints that their Cluster references. The specs are compared as written, so a missing
// field differs from one set to its default. The names of the documents and the order of
// vxlanSourceSubnets do not matter.
func Endpoint(nodes []string, documents func(name string) ([]config.Document, error)) (string, error) {
	var members []string
	held := map[string]map[string]map[string]any{}
	docsOf := map[string]config.Documents{}
	for _, n := range nodes {
		docs, err := documents(n)
		if err != nil {
			return "", err
		}
		s, err := clusterSpecs(docs)
		if err != nil {
			return "", fmt.Errorf("node %s: %w", n, err)
		}
		if s["Cluster"] != nil {
			members = append(members, n)
			held[n] = s
			docsOf[n] = docs
		}
	}
	if len(members) == 0 {
		return "", nil
	}
	for _, kind := range clusterKinds {
		if err := alike(kind, members, func(n string) map[string]any { return held[n][kind] }); err != nil {
			return "", err
		}
	}
	first := docsOf[members[0]]
	kdoc, _ := first.Single(API, "Cluster")
	var k clusterSpec
	if err := kdoc.DecodeSpec(&k); err != nil {
		return "", fmt.Errorf("node %s: %w", members[0], err)
	}
	// Without an endpoint, which the schema refuses, there is no URL.
	if k.Endpoint.EndpointRef.Name == "" {
		return "", nil
	}
	// The Cluster specs are the same, so every node references the same Endpoints.
	for _, name := range k.endpointNames() {
		if err := alike("Endpoint", members, func(n string) map[string]any { return endpointSpec(docsOf[n], name) }); err != nil {
			return "", err
		}
	}
	e, err := k.endpoint(first)
	if err != nil {
		return "", fmt.Errorf("node %s: %s: %w", members[0], kdoc, err)
	}
	return e.url, nil
}

// endpointNames returns the names of the Endpoints that the Cluster spec references, without
// duplicates.
func (k clusterSpec) endpointNames() []string {
	names := []string{k.Endpoint.EndpointRef.Name}
	if v := k.VIP.EndpointRef; v != nil && v.Name != names[0] {
		names = append(names, v.Name)
	}
	return names
}

// endpointSpec returns the spec of the Endpoint document with the name in docs, or nil without one.
func endpointSpec(docs config.Documents, name string) map[string]any {
	for _, d := range docs.Of(config.CoreAPI, "Endpoint") {
		if d.Name == name {
			spec, _ := d.Object["spec"].(map[string]any)
			if spec == nil {
				spec = map[string]any{}
			}
			return spec
		}
	}
	return nil
}

// clusterSpecs returns the spec of each cluster kind in docs, or nil if there is no such document.
func clusterSpecs(docs []config.Document) (map[string]map[string]any, error) {
	found := map[string][]map[string]any{}
	for _, d := range docs {
		if d.APIVersion == API && slices.Contains(clusterKinds, d.Kind) {
			spec, _ := d.Object["spec"].(map[string]any)
			if spec == nil {
				spec = map[string]any{}
			}
			found[d.Kind] = append(found[d.Kind], spec)
		}
	}
	out := map[string]map[string]any{}
	for _, kind := range clusterKinds {
		switch n := len(found[kind]); {
		case n == 1:
			out[kind] = found[kind][0]
		case n > 1:
			return nil, fmt.Errorf("its files hold %d %s documents, not one", n, kind)
		}
	}
	return out, nil
}

// alike returns an error if the nodes' specs of the kind differ. spec returns nil for a node
// without one.
//
// If some nodes have no spec, the message lists the nodes of each spec, in the order of their first
// node. Otherwise it has the first field that differs, in config.ComparePaths order, and the nodes
// of each of its values. The order of Flannel's vxlanSourceSubnets does not matter.
func alike(kind string, nodes []string, spec func(string) map[string]any) error {
	specs := make([]any, len(nodes))
	missing := false
	for i, n := range nodes {
		if s := spec(n); s != nil {
			specs[i] = normalized(kind, s)
		} else {
			missing = true
		}
	}
	var parts []string
	if missing {
		groups := groupNodes(nodes, specs)
		if len(groups) == 1 {
			return nil
		}
		seen := false
		for _, g := range groups {
			which := "another"
			switch {
			case g.value == nil:
				which = "none"
			case !seen:
				which, seen = "one", true
			}
			parts = append(parts, which+" on "+strs.And(g.nodes))
		}
	} else {
		field, values := firstDifference(specs)
		if field == "" {
			return nil
		}
		for i, g := range groupNodes(nodes, values) {
			part := g.value.(string) + " on " + strs.And(g.nodes)
			if i == 0 {
				part = field + " is " + part
			}
			parts = append(parts, part)
		}
	}
	return fmt.Errorf("the nodes hold different %s specs: %s; every node of the cluster holds the same Cluster, Flannel, ClusterRegistry and Endpoint specs", kind, strings.Join(parts, ", "))
}

// normalized returns a spec of the kind in the form that alike compares. It sorts Flannel's
// vxlanSourceSubnets, because their order does not matter to flannel.
func normalized(kind string, spec map[string]any) map[string]any {
	subnets, ok := spec["vxlanSourceSubnets"].([]any)
	if kind != "Flannel" || !ok {
		return spec
	}
	sorted := slices.Clone(subnets)
	slices.SortStableFunc(sorted, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	out := maps.Clone(spec)
	out["vxlanSourceSubnets"] = sorted
	return out
}

// firstDifference returns the first field that differs among the specs, such as
// spec.vip.addresses[0], and each spec's value as JSON or "unset". If the difference is in lists of
// different lengths, the field is the list and the values are the whole lists. The field is "" if
// the specs are equal.
func firstDifference(specs []any) (string, []any) {
	if !slices.ContainsFunc(specs, func(s any) bool { return !reflect.DeepEqual(s, specs[0]) }) {
		return "", nil
	}
	leaves := make([]map[string]config.Leaf, len(specs))
	union := map[string]config.Leaf{}
	for i, s := range specs {
		leaves[i] = config.Leaves(s)
		maps.Copy(union, leaves[i])
	}
	paths := slices.SortedFunc(maps.Values(union), func(a, b config.Leaf) int { return config.ComparePaths(a.Path, b.Path) })
	for i, p := range paths {
		key := strings.Join(p.Path, "\x00")
		values := make([]any, len(specs))
		holder, empty := 0, true
		for j := range specs {
			values[j] = "unset"
			if l, ok := leaves[j][key]; ok {
				values[j], holder = l.Value, j
				empty = empty && (l.Value == "{}" || l.Value == "[]")
			}
		}
		// Skip an empty object or list if another spec has fields below it. One of those fields is
		// reported.
		if empty && i+1 < len(paths) && len(paths[i+1].Path) > len(p.Path) && slices.Equal(paths[i+1].Path[:len(p.Path)], p.Path) {
			continue
		}
		if !slices.ContainsFunc(values, func(v any) bool { return v != values[0] }) {
			continue
		}
		for n := 1; n < len(p.Path); n++ {
			if list, values := listsOf(specs, p.Path[:n]); list {
				return "spec." + config.ShowPath(specs[holder], p.Path[:n]), values
			}
		}
		return "spec." + config.ShowPath(specs[holder], p.Path), values
	}
	// These specs differ although their fields look the same, for example {"0": 1} and [1].
	whole := make([]any, len(specs))
	for i, s := range specs {
		whole[i] = show(s)
	}
	return "spec", whole
}

// listsOf reports whether the specs have lists of different lengths at path. If so, it also returns
// each spec's value there as JSON or "unset".
func listsOf(specs []any, path []string) (bool, []any) {
	values := make([]any, len(specs))
	lengths := map[int]bool{}
	for i, s := range specs {
		values[i] = "unset"
		v, ok := s, true
		for _, step := range path {
			switch c := v.(type) {
			case map[string]any:
				v, ok = c[step]
			case []any:
				n, err := strconv.Atoi(step)
				ok = err == nil && n < len(c)
				if ok {
					v = c[n]
				}
			default:
				ok = false
			}
			if !ok {
				break
			}
		}
		if !ok {
			continue
		}
		list, isList := v.([]any)
		if !isList {
			return false, nil
		}
		lengths[len(list)] = true
		values[i] = show(v)
	}
	return len(lengths) > 1, values
}

// show returns a value as JSON without HTML escaping.
func show(v any) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// valueGroup is the nodes with the same value, in their order.
type valueGroup struct {
	value any
	nodes []string
}

// groupNodes groups the nodes by their values. The groups are in the order of their first node.
func groupNodes(nodes []string, values []any) []*valueGroup {
	var groups []*valueGroup
	for i, n := range nodes {
		j := slices.IndexFunc(groups, func(g *valueGroup) bool { return reflect.DeepEqual(g.value, values[i]) })
		if j < 0 {
			groups = append(groups, &valueGroup{value: values[i]})
			j = len(groups) - 1
		}
		groups[j].nodes = append(groups[j].nodes, n)
	}
	return groups
}
