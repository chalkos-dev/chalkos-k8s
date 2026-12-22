package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/vxlan"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
)

// addressesTarget is the systemd target that is reached once the node's addresses have settled.
const addressesTarget = "chalkos-node-addresses.target"

// Resolver waits up to timeout for the addresses the selector picks.
type Resolver func(sel nodeip.Selector, timeout time.Duration) ([]nodeip.Address, error)

// WaitForAddresses waits for the addresses the selector picks among the node's own.
func WaitForAddresses(sel nodeip.Selector, timeout time.Duration) ([]nodeip.Address, error) {
	log.Printf("picking the node's addresses, %s, waiting up to %v", sel, timeout)
	picked, err := nodeip.Wait(context.Background(), sel, timeout)
	if err != nil {
		return nil, err
	}
	log.Printf("the node's addresses are %v", picked)
	return picked, nil
}

// pickAddresses waits for the node's addresses and checks that flannel's VXLAN can use them.
func (s State) pickAddresses(c kubernetes.Cluster, n kubernetes.Node, resolve Resolver) ([]nodeip.Address, error) {
	sel, err := s.nodeSelector(c, n)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(c.NodeIP.Timeout) * time.Second
	picked, err := resolve(sel, timeout)
	if err != nil {
		// Units that add the node's addresses, such as a routing daemon's, are ordered before the
		// target, and the preparation runs after it. The resolver returns an error only after its
		// deadline (nodeip.Wait), so the whole timeout has passed.
		err = fmt.Errorf("%w, %v after %s", err, timeout, addressesTarget)
	}
	if _, ok := errors.AsType[*nodeip.PinnedError](err); ok {
		return nil, fmt.Errorf("%w; restore it, or remove the node's etcd member with chalkctl k8s etcd-remove-member --member %s and reinstall the node", err, n.Name)
	}
	if err != nil {
		return nil, err
	}
	if err := checkFlannelLinks(c, picked); err != nil {
		return nil, err
	}
	if c.Flannel != nil {
		if err := checkVXLANSources(picked, c.VXLANSources()); err != nil {
			return nil, err
		}
	}
	return picked, nil
}

// checkFlannelLinks refuses node addresses on interfaces that flannel's VXLAN cannot use:
//   - Unless an MTU is set, flannel takes it from the interface with the node's address. The MTU
//     of a loopback interface is far larger than that of any network.
//   - flannel gives its VXLAN devices that MTU minus 50. The kernel limits them to the interface's
//     MTU minus the encapsulation, which is 50 for IPv4 and 70 for IPv6, and does not tell flannel.
//     A dummy interface therefore needs room for the MTU that is set.
func checkFlannelLinks(c kubernetes.Cluster, picked []nodeip.Address) error {
	if c.Flannel == nil {
		return nil
	}
	for _, a := range picked {
		switch {
		case a.Link.Loopback && c.Flannel.MTU == 0:
			return fmt.Errorf("the node's address %s is on the loopback interface %s, whose MTU flannel would take; set the Flannel document's spec.mtu", a.IP, a.Interface)
		case a.Link.Kind == "dummy" && c.Flannel.MTU > 0:
			need := c.Flannel.MTU
			if a.IP.Is6() {
				need += 20
			}
			if a.Link.MTU < need {
				return fmt.Errorf("the node's address %s is on the dummy interface %s with MTU %d; flannel's %s VXLAN with the Flannel document's MTU %d needs an MTU of at least %d there", a.IP, a.Interface, a.Link.MTU, nodeip.FamilyOf(a.IP), c.Flannel.MTU, need)
			}
		}
	}
	return nil
}

// ReadNodeIPs reads the addresses that Prepare picked, starting with the primary family's.
func (s State) ReadNodeIPs() ([]netip.Addr, error) {
	return readAddresses(s.NodeIP())
}

// WritePin pins the node to the addresses, which the preparation picked and etcd advertises.
func (s State) WritePin(ips []netip.Addr) error {
	if len(ips) == 0 {
		return errors.New("pin the node's addresses: there are none")
	}
	return atomicfile.WriteFile(s.Pin(), nodeIPFile(ips), 0o644)
}

// ReadPin returns the addresses the node is pinned to, or nil if it is not pinned.
func (s State) ReadPin() ([]netip.Addr, error) {
	pin, err := readAddresses(s.Pin())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return pin, err
}

// readAddresses reads a file of addresses in the format of nodeIPFile, one per line. IPv4-mapped
// addresses are converted to IPv4. A file without an address is refused.
func readAddresses(path string) ([]netip.Addr, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	for _, line := range strings.Fields(string(data)) {
		ip, err := netip.ParseAddr(line)
		if err != nil || ip.Zone() != "" {
			return nil, fmt.Errorf("%s holds %q, which is not an address", path, line)
		}
		ips = append(ips, ip.Unmap())
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s holds no address", path)
	}
	return ips, nil
}

// nodeIPFile returns the content of an address file, one address per line.
func nodeIPFile(ips []netip.Addr) []byte {
	var b strings.Builder
	for _, ip := range ips {
		b.WriteString(ip.String() + "\n")
	}
	return []byte(b.String())
}

// nodeSelector returns how the node picks its addresses. A pinned control-plane node waits for
// exactly its pinned addresses. Any other node selects them by the settings of its cluster and its
// own.
func (s State) nodeSelector(c kubernetes.Cluster, n kubernetes.Node) (nodeip.Selector, error) {
	if c.Kind == kubernetes.KindControlPlane {
		pin, err := s.ReadPin()
		if err != nil {
			return nodeip.Selector{}, err
		}
		if pin != nil {
			sel := nodeip.Selector{Fixed: pin, Pinned: true, SameInterface: c.Flannel != nil && len(pin) > 1}
			for _, ip := range pin {
				sel.Families = append(sel.Families, nodeip.FamilyOf(ip))
			}
			// The pin has one address for each family the cluster was created with, starting with
			// the primary one. Different families, or a different order, would change the cluster's
			// addressing and the addresses by which etcd's peers know the node.
			if families := c.Families(); !slices.Equal(sel.Families, families) {
				return nodeip.Selector{}, fmt.Errorf("the cluster was created with families %v; ipFamilies is %v; changing the families of a running cluster is not supported",
					sel.Families, families)
			}
			return sel, nil
		}
	}
	return c.NodeIPSelector(n)
}

// checkVXLANSources refuses picked addresses outside the ranges from which the other nodes accept
// VXLAN. The node's config was already checked, but an address picked from the subnets is known
// only at boot.
func checkVXLANSources(picked []nodeip.Address, sources []netip.Prefix) error {
	addrs := make([]netip.Addr, len(picked))
	for i, a := range picked {
		addrs[i] = a.IP
	}
	return kubernetes.CheckVXLANSources(sources, addrs)
}

// vxlanAccept returns what the firewall's VXLAN rule accepts for the node's addresses.
func vxlanAccept(picked []nodeip.Address, sources []netip.Prefix) vxlan.Accept {
	a := vxlan.Accept{Sources: sources}
	for _, p := range picked {
		a.Destinations = append(a.Destinations, vxlan.DestinationOf(p))
	}
	return a
}

// Firewall accepts VXLAN as described in the file p.VXLAN(). Without the file it accepts none.
type Firewall func(p Paths) error

// VXLANRule returns the Firewall that fills the table k8s-vxlan from p.VXLAN() with rule. rule
// prints the table to the journal, and an error refers to it.
func VXLANRule(rule vxlan.Rule) Firewall {
	return func(p Paths) error {
		if err := rule.Apply(p.VXLAN()); err != nil {
			name := "<node>"
			if n, rerr := kubernetes.ReadNode(p.NodeFile); rerr == nil {
				name = n.Name
			}
			return fmt.Errorf("accept VXLAN to the node's address: %w; see chalkctl logs %s --unit k8s-prepare", err, name)
		}
		return nil
	}
}
