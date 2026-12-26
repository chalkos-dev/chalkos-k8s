// Package vxlan fills the nftables table k8s-vxlan. With it the firewall accepts flannel's VXLAN
// only if it is sent to the node's addresses.
//
// The NixOS firewall drops what its own input chain does not accept, whatever other tables do. The
// table therefore only marks VXLAN packets sent to the node's addresses, and the firewall accepts
// packets with Mark (see modules/k8s/firewall.nix). Reloading the firewall does not change the
// table.
//
// With source ranges, the table also drops VXLAN that pods send through the node to addresses in
// these ranges.
package vxlan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
	"github.com/chalkos-dev/chalkos/pkg/strs"
	"github.com/chalkos-dev/chalkos/pkg/tool"
)

const (
	// tableName is the name of the table, of the inet family.
	tableName = "k8s-vxlan"
	// Mark is the packet mark bit with which the firewall accepts VXLAN. kube-proxy (0x4000,
	// 0x8000) and flannel do not use it.
	Mark = "0x01000000"
	// vxlanPort is flannel's VXLAN port.
	vxlanPort = 8472
	// lockFile is locked during a run, so that only one runs on a node at a time. It is in the
	// runtime directory of k8s-prepare, whose sandbox makes the rest of /run read-only.
	lockFile = kubernetes.RunDir + "/.vxlan-rule.lock"
)

// Destination is an address of the node that accepts VXLAN.
type Destination struct {
	IP netip.Addr
	// AnyInterface accepts VXLAN on any interface except those of the pod network and kube-proxy.
	// Otherwise VXLAN must arrive on the interface with IP.
	AnyInterface bool
}

// DestinationOf returns the destination for a node address. An address on a network interface
// accepts VXLAN only on that interface.
//
// An address on a loopback or dummy interface accepts it on any interface. Routers reach the node
// at such an address through its other interfaces, for example if a routing daemon announces it.
func DestinationOf(a nodeip.Address) Destination {
	return Destination{IP: a.IP, AnyInterface: a.Link.Loopback || a.Link.Kind == "dummy"}
}

// Accept is what the table accepts: VXLAN to the destinations, at most one per family, from the
// sources. Without sources it accepts VXLAN from anywhere.
type Accept struct {
	Destinations []Destination
	Sources      []netip.Prefix
}

// Marshal writes a line "destination <address> <interface|any>" for each destination and a line
// "source <range>" for each source range.
func (a Accept) Marshal() []byte {
	var b strings.Builder
	for _, d := range a.Destinations {
		mode := "interface"
		if d.AnyInterface {
			mode = "any"
		}
		fmt.Fprintf(&b, "destination %s %s\n", d.IP, mode)
	}
	for _, s := range a.Sources {
		fmt.Fprintf(&b, "source %s\n", s)
	}
	return []byte(b.String())
}

// parseAccept reads the format of Marshal and refuses any other line. There must be at least one
// destination and at most one per family. Addresses with a zone are refused.
func parseAccept(data []byte) (Accept, error) {
	var a Accept
	text := string(data)
	if text == "" {
		return Accept{}, errors.New("no destination")
	}
	families := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		fields := strings.Split(line, " ")
		switch {
		case len(fields) == 3 && fields[0] == "destination":
			ip, err := netip.ParseAddr(fields[1])
			if err != nil || ip.Zone() != "" {
				return Accept{}, fmt.Errorf("%q is not an address", fields[1])
			}
			fam := nftFamily(nodeip.FamilyOf(ip))
			if families[fam] {
				return Accept{}, fmt.Errorf("a second %s destination %s", fam, ip)
			}
			families[fam] = true
			if fields[2] != "interface" && fields[2] != "any" {
				return Accept{}, fmt.Errorf("%q is neither interface nor any", fields[2])
			}
			a.Destinations = append(a.Destinations, Destination{IP: ip, AnyInterface: fields[2] == "any"})
		case len(fields) == 2 && fields[0] == "source":
			p, err := netip.ParsePrefix(fields[1])
			if err != nil {
				return Accept{}, fmt.Errorf("%q is not a range in CIDR notation", fields[1])
			}
			a.Sources = append(a.Sources, p.Masked())
		default:
			return Accept{}, fmt.Errorf("the line %q", line)
		}
	}
	if len(a.Destinations) == 0 {
		return Accept{}, errors.New("no destination")
	}
	return a, nil
}

// nftFamily returns nft's name for an address family: ip or ip6.
func nftFamily(f nodeip.Family) string {
	if f == nodeip.IPv6 {
		return "ip6"
	}
	return "ip"
}

// dropAll is the forward chain that drops all VXLAN the node forwards. It is used if the cluster's
// ranges cannot be read.
var dropAll = []string{fmt.Sprintf("udp dport %d drop", vxlanPort)}

// forwardRules returns the forward chain's rules from the cluster's ranges.
//
// The node masquerades what pods send to other nodes behind its own address, which is in the source
// ranges. Pods could therefore send VXLAN that the other nodes accept as coming from this node. The
// chain drops such packets when the node forwards them, for each family of the cluster with source
// ranges. flannel's own VXLAN is sent by the node and not forwarded.
//
// Source ranges of a family that the cluster does not have are skipped. A family without a pod
// range and an invalid source range are errors. The caller then uses dropAll.
func forwardRules(c kubernetes.Cluster) ([]string, error) {
	for _, s := range c.VXLANSources() {
		if !s.IsValid() {
			return nil, errors.New("a source range is empty")
		}
	}
	var rules []string
	for _, f := range c.Families() {
		fam := nftFamily(f)
		pods := c.PodCIDRs.Of(f)
		if !pods.IsValid() || nodeip.FamilyOf(pods.Addr()) != f {
			return nil, fmt.Errorf("no %s pod range", f)
		}
		var sources []netip.Prefix
		for _, s := range c.VXLANSources() {
			if nodeip.FamilyOf(s.Addr()) == f {
				sources = append(sources, s.Masked())
			}
		}
		if len(sources) > 0 {
			rules = append(rules, fmt.Sprintf("%s saddr { %s } %s daddr { %s } udp dport %d drop",
				fam, pods.Masked(), fam, strs.Join(sources, ", "), vxlanPort))
		}
	}
	return rules, nil
}

// readForward reads the cluster file but does not check the rest of the cluster. The forward chain
// then works even if something else in the file or in the preparation is wrong.
func readForward(clusterFile string) ([]string, error) {
	data, err := os.ReadFile(clusterFile)
	if err != nil {
		return nil, err
	}
	var c kubernetes.Cluster
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", clusterFile, err)
	}
	return forwardRules(c)
}

// ruleset returns the table that marks the VXLAN in accept and has the given forward rules. It is
// replaced in one transaction.
//   - Its input chain runs before the firewall's, which drops what it does not accept. The chain
//     clears the mark first, so that only these rules can set it.
//   - Its clear chain runs after the firewall's and removes the mark again. This includes packets
//     that the firewall accepted before it checked the mark, such as those on lo or of established
//     connections, and the packets inside VXLAN.
func ruleset(accept Accept, forward []string) string {
	clear := fmt.Sprintf("meta mark & %[1]s == %[1]s meta mark set meta mark ^ %[1]s", Mark)
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %[1]s\ndelete table inet %[1]s\ntable inet %[1]s {\n", tableName)
	b.WriteString("  chain input {\n    type filter hook input priority filter - 1; policy accept;\n")
	b.WriteString("    " + clear + "\n")
	for _, rule := range inputRules(accept) {
		b.WriteString("    " + rule + "\n")
	}
	b.WriteString("  }\n")
	b.WriteString("  chain clear {\n    type filter hook input priority filter + 1; policy accept;\n")
	b.WriteString("    " + clear + "\n  }\n")
	if len(forward) > 0 {
		b.WriteString("  chain forward {\n    type filter hook forward priority filter; policy accept;\n")
		for _, rule := range forward {
			b.WriteString("    " + rule + "\n")
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// inputRules returns the rules that mark VXLAN to each destination. If there are source ranges, a
// family without one accepts no VXLAN.
//
// The ranges limit who may send VXLAN, but a source inside them can be forged. The kernel drops an
// IPv4 packet from the network that has one of the node's own addresses as its source, because
// accept_local is off. IPv6 has no such check.
func inputRules(accept Accept) []string {
	var interfaces []string
	for _, prefix := range nodeip.KubernetesInterfaces() {
		interfaces = append(interfaces, fmt.Sprintf("%q", prefix+"*"))
	}
	slices.Sort(interfaces)
	var rules []string
	for _, d := range accept.Destinations {
		f := nodeip.FamilyOf(d.IP)
		fam := nftFamily(f)
		rule := fmt.Sprintf("%s daddr %s udp dport %d", fam, d.IP, vxlanPort)
		if len(accept.Sources) > 0 {
			var sources []netip.Prefix
			for _, s := range accept.Sources {
				if nodeip.FamilyOf(s.Addr()) == f {
					sources = append(sources, s)
				}
			}
			if len(sources) == 0 {
				continue
			}
			rule = fmt.Sprintf("%s saddr { %s } %s", fam, strs.Join(sources, ", "), rule)
		}
		if d.AnyInterface {
			// Exclude the interfaces of the pod network and kube-proxy, because pods could send
			// VXLAN there.
			rule += " iifname != { " + strings.Join(interfaces, ", ") + " }"
		} else {
			rule += " fib daddr . iif type local"
		}
		rules = append(rules, rule+" meta mark set meta mark | "+Mark)
	}
	return rules
}

// Rule fills the table on a node.
type Rule struct {
	// LockFile is locked during a run, so that only one runs at a time. The preparation runs the
	// rule before and after it picks the node's addresses, and the last run must see the current
	// files.
	LockFile string
	// ClusterFile is the file with the cluster, whose ranges the forward chain uses.
	ClusterFile string
	// NFT runs nft with the arguments and passes input on its standard input.
	NFT func(input string, args ...string) error
}

// Default returns the Rule for a node, which runs the nft on the PATH.
func Default() Rule {
	return Rule{LockFile: lockFile, ClusterFile: kubernetes.ClusterFile, NFT: runNFT}
}

func runNFT(input string, args ...string) error {
	out, err := tool.ExecRunner{}.Exec(context.Background(), tool.Cmd{Name: "nft", Args: args, Stdin: []byte(input), Quiet: true})
	if len(out) > 0 {
		_, _ = os.Stdout.Write(out)
	}
	return err
}

// Apply fills the table from file, which has the format of Accept.Marshal, and prints the table to
// the standard output.
//
// If file is "" or does not exist, the input chain stays empty. If it cannot be read or parsed, the
// chain stays empty too and Apply fails.
//
// The forward chain comes from the cluster file. If that cannot be read, all forwarded VXLAN is
// dropped.
//
// If nft refuses the ruleset, Apply loads an empty input chain and drops all forwarded VXLAN. If
// that fails too, it deletes the table, so that no rules of an earlier run stay.
func (r Rule) Apply(file string) error {
	unlock, err := lock(r.LockFile)
	if err != nil {
		return errors.Join(fmt.Errorf("lock %s: %w", r.LockFile, err), r.empty(dropAll))
	}
	defer unlock()

	forward, err := readForward(r.ClusterFile)
	if err != nil {
		log.Printf("the cluster's ranges are unknown: %v; pods' VXLAN is dropped wherever it goes", err)
		forward = dropAll
	}

	var accept Accept
	var refused error
	if file != "" {
		data, err := os.ReadFile(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return errors.Join(err, r.empty(forward))
		default:
			if accept, err = parseAccept(data); err != nil {
				refused = fmt.Errorf("%s does not hold the node's addresses: %w; VXLAN stays refused", file, err)
			}
		}
	}

	if err := r.NFT(ruleset(accept, forward), "-f", "-"); err != nil {
		refused = errors.Join(refused, fmt.Errorf("VXLAN stays refused and forwarded VXLAN is dropped: %w", err))
		if err := r.empty(dropAll); err != nil {
			return errors.Join(refused, err)
		}
	}
	if err := r.NFT("", "list", "table", "inet", tableName); err != nil {
		return errors.Join(refused, err)
	}
	return refused
}

// empty empties the input chain and sets the forward rules. If nft refuses that, it deletes the
// table.
func (r Rule) empty(forward []string) error {
	err := r.NFT(ruleset(Accept{}, forward), "-f", "-")
	if err == nil {
		return nil
	}
	if derr := r.NFT("", "delete", "table", "inet", tableName); derr != nil {
		return errors.Join(err, derr)
	}
	return nil
}

// lock locks the lock file and waits for other runs to finish.
func lock(path string) (unlock func(), err error) {
	f, err := atomicfile.Lock(path, 0o644, true)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}
