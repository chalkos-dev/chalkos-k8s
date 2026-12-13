package translate

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// The labels a kubelet may set on its own Node (k8s.io/kubelet's IsKubeletLabel in Kubernetes
// 1.37): it refuses other labels in the kubernetes.io and k8s.io namespaces and does not start.
var kubeletLabels = []string{
	"kubernetes.io/hostname", "topology.kubernetes.io/zone", "topology.kubernetes.io/region",
	"failure-domain.beta.kubernetes.io/zone", "failure-domain.beta.kubernetes.io/region",
	"beta.kubernetes.io/instance-type", "node.kubernetes.io/instance-type", "kubernetes.io/os",
	"kubernetes.io/arch", "beta.kubernetes.io/os", "beta.kubernetes.io/arch",
}

var kubeletLabelNamespaces = []string{"kubelet.kubernetes.io", "node.kubernetes.io"}

func inNamespace(namespace, ns string) bool {
	return namespace == ns || strings.HasSuffix(namespace, "."+ns)
}

func refusedLabel(key string) bool {
	namespace, _, found := strings.Cut(key, "/")
	if !found {
		namespace = ""
	}
	in := func(namespaces ...string) bool {
		return slices.ContainsFunc(namespaces, func(ns string) bool { return inNamespace(namespace, ns) })
	}
	return in("kubernetes.io", "k8s.io") && !slices.Contains(kubeletLabels, key) && !in(kubeletLabelNamespaces...)
}

// Node is the Kubernetes settings of the node called name from its documents: those of its Node
// document, which the cluster c was built with, its Host's hostname and its Network documents'
// static addresses. It refuses settings the kubelet would not start with. The errors come in this
// order: a provider ID that is no single kubelet argument, refused labels and taints, swap volumes
// by name, then the node's addresses.
func Node(docs config.Documents, name string, c kubernetes.Cluster) (kubernetes.NodeSettings, error) {
	if name == "" {
		return kubernetes.NodeSettings{}, errors.New("the node has no name")
	}
	var spec nodeSpec
	if d, ok := docs.Single(API, "Node"); ok {
		if err := d.DecodeSpec(&spec); err != nil {
			return kubernetes.NodeSettings{}, err
		}
	}
	labels := map[string]string{}
	maps.Copy(labels, spec.Labels)
	taints := []kubernetes.Taint{}
	for _, t := range spec.Taints {
		taints = append(taints, kubernetes.Taint{Key: t.Key, Value: deref(t.Value), Effect: t.Effect})
	}
	static := config.StaticAddresses(docs)
	ips, ipErrs := nodeIPs(spec, c, static)
	errs := slices.Concat(checkProviderID(deref(spec.ProviderID)), checkLabels(spec.Labels), checkTaints(taints), checkSwap(docs), ipErrs)
	if len(errs) > 0 {
		return kubernetes.NodeSettings{}, fmt.Errorf("invalid Kubernetes settings:\n- %s", strings.Join(errs, "\n- "))
	}
	if static == nil {
		static = []string{}
	}
	return kubernetes.NodeSettings{
		NodeName: name, Hostname: config.Hostname(docs), NodeIPs: ips, ValidSubnets: spec.NodeIP.ValidSubnets,
		Addresses: static, ProviderID: deref(spec.ProviderID), Labels: labels, Taints: taints,
	}, nil
}

// checkProviderID refuses a provider ID that the kubelet's arguments would not carry as one
// argument, --provider-id: it would add arguments of its own, lose its quotes, or lose its
// backslashes.
func checkProviderID(id string) []string {
	if kubernetes.KubeletArgument(id) {
		return nil
	}
	return []string{fmt.Sprintf("Node: providerID %q: a provider ID cannot hold whitespace, quotes, control characters or backslashes, as it is one of the kubelet's arguments", id)}
}

// checkLabels refuses, by key, the labels the kubelet does not parse and those it may not set on
// its own Node. A label that parses holds no whitespace, quotes or backslashes, so it stays within
// its kubelet argument.
func checkLabels(labels map[string]string) []string {
	var errs []string
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		if why := checkKeyValue(key, labels[key]); len(why) > 0 {
			errs = append(errs, fmt.Sprintf("Node: label %q: %s", key, strings.Join(why, "; ")))
		} else if refusedLabel(key) {
			errs = append(errs, fmt.Sprintf("Node: label %q: the kubelet sets labels in the kubernetes.io and k8s.io namespaces on its own node only under kubelet.kubernetes.io/ and node.kubernetes.io/ or from the list %s", key, strings.Join(kubeletLabels, ", ")))
		}
	}
	return errs
}

// checkTaints refuses the taints the kubelet does not parse, by key, in the order given.
func checkTaints(taints []kubernetes.Taint) []string {
	var errs []string
	for _, t := range taints {
		why := checkKeyValue(t.Key, t.Value)
		if !slices.Contains([]string{"NoSchedule", "PreferNoSchedule", "NoExecute"}, t.Effect) {
			why = append(why, fmt.Sprintf("effect %q: not NoSchedule, PreferNoSchedule or NoExecute", t.Effect))
		}
		if len(why) > 0 {
			errs = append(errs, fmt.Sprintf("Node: taint %q: %s", t.Key, strings.Join(why, "; ")))
		}
	}
	return errs
}

// checkKeyValue is why the kubelet refuses key and value as a label's or taint's, or none if it
// takes them.
func checkKeyValue(key, value string) []string {
	var why []string
	if errs := validation.IsQualifiedName(key); len(errs) > 0 {
		why = append(why, "key: "+strings.Join(errs, ", "))
	}
	if errs := validation.IsValidLabelValue(value); len(errs) > 0 {
		why = append(why, fmt.Sprintf("value %q: %s", value, strings.Join(errs, ", ")))
	}
	return why
}

// checkSwap refuses swap volumes, by name, which the kubelet does not run with.
func checkSwap(docs config.Documents) []string {
	var errs []string
	for _, d := range docs {
		if d.Kind != "Volume" || d.APIVersion != storageAPI {
			continue
		}
		if spec, _ := d.Object["spec"].(map[string]any); spec["format"] == "swap" {
			errs = append(errs, fmt.Sprintf("Volume %s: a swap volume on a Kubernetes node; the kubelet refuses to run with swap (failSwapOn)", d.Name))
		}
	}
	return errs
}

// storageAPI is the apiVersion of chalkos's Volume documents.
const storageAPI = "storage.chalkos.dev/v1alpha1"

// nodeIPs are the addresses the node of spec registers with in the cluster c: those its Node
// document gives, or else defaultNodeIPs of static. It also returns why they, or the subnets the
// node picks its addresses from, do not fit the cluster.
func nodeIPs(spec nodeSpec, c kubernetes.Cluster, static []string) ([]string, []string) {
	families := c.Families()
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	subnets := c.NodeIP.ValidSubnets
	// The node's own subnets replace the cluster's as a whole.
	if spec.NodeIP.ValidSubnets != nil {
		subnets = spec.NodeIP.ValidSubnets
	}
	_, subnetErr := nodeip.ParseFilter(spec.NodeIP.ValidSubnets)
	if subnetErr != nil {
		add("Node: nodeIP: %v", subnetErr)
	}
	ips := spec.NodeIP.Addresses
	if ips == nil {
		ips = defaultNodeIPs(static, families, subnets)
	}
	counts := map[nodeip.Family]int{}
	var addrs []netip.Addr
	// The schema's format ip has checked the Node's addresses, and defaultNodeIPs takes the static
	// addresses that parse alone.
	for _, a := range ips {
		if ip, err := netip.ParseAddr(a); err == nil {
			counts[nodeip.FamilyOf(ip)]++
			addrs = append(addrs, ip)
		}
	}
	all := []nodeip.Family{nodeip.IPv4, nodeip.IPv6}
	for _, f := range all {
		if counts[f] > 1 {
			add("Node: nodeIP.addresses: more than one %s address; give at most one per family", f)
		}
	}
	for _, f := range all {
		if counts[f] > 0 && !slices.Contains(families, f) {
			add("Node: nodeIP.addresses: an %s address, but the cluster's ipFamilies are [ %s ]", f, strs.Join(families, " "))
		}
	}
	// The other nodes take VXLAN only from vxlanSourceSubnets, so every address the node has or
	// may pick must lie in them; the node checks the addresses it picks at boot again.
	sources := c.VXLANSources()
	if err := kubernetes.CheckVXLANSources(sources, addrs); err != nil {
		add("Node: nodeIP.addresses: %v", err)
	}
	for _, s := range subnets {
		p, err := netip.ParsePrefix(s)
		if err == nil && !kubernetes.InVXLANSources(sources, p) {
			add("Node: the node picks its address from %s, which is not inside vxlanSourceSubnets, from which alone the other nodes take VXLAN", s)
		}
	}
	// Invalid subnets are reported above; which families they would pick from is moot.
	if subnetErr == nil {
		for _, f := range families {
			if counts[f] == 0 && !picks(subnets, f) {
				add("Node: no %s address in nodeIP.addresses, and no %s subnet in the nodeIP.validSubnets that apply, so the node cannot pick its %s address", f, f, f)
			}
		}
	}
	return ips, errs
}

// defaultNodeIPs are the first static address of each of the cluster's families, or none when
// subnets apply to the node, which then picks every address at boot.
func defaultNodeIPs(static []string, families []nodeip.Family, subnets []string) []string {
	nodeIPs := []string{}
	if len(subnets) > 0 {
		return nodeIPs
	}
	for _, f := range families {
		for _, a := range static {
			if ip, err := netip.ParseAddr(a); err == nil && nodeip.FamilyOf(ip) == f {
				nodeIPs = append(nodeIPs, a)
				break
			}
		}
	}
	return nodeIPs
}

// picks tells whether a node picks an address of family f from subnets: when they include one of
// f or include none at all.
func picks(subnets []string, f nodeip.Family) bool {
	anyIncluded := false
	for _, s := range subnets {
		if strings.HasPrefix(s, "!") {
			continue
		}
		anyIncluded = true
		if p, err := netip.ParsePrefix(s); err == nil && nodeip.FamilyOf(p.Addr()) == f {
			return true
		}
	}
	return !anyIncluded
}
