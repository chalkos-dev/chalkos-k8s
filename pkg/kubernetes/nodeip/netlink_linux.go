package nodeip

import (
	"fmt"
	"net"
	"net/netip"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/chalkos-dev/chalkos-k8s/pkg/netdump"
)

// SystemAddresses lists the addresses of the node's interfaces that are up. It leaves out addresses
// at which the node cannot be reached or with which it should not be registered (see usable).
//
// The addresses and the kinds of the interfaces come from netlink, because net.Interfaces does not
// report these flags. If either dump is interrupted, both are read again, so that the link indices
// that match them come from the same attempt.
func SystemAddresses() ([]Address, error) {
	return systemAddresses(netlink.LinkList, func() ([]netlink.Addr, error) {
		return netlink.AddrList(nil, netlink.FAMILY_ALL)
	})
}

func systemAddresses(links func() ([]netlink.Link, error), addresses func() ([]netlink.Addr, error)) ([]Address, error) {
	return netdump.Complete(func() ([]Address, error) {
		ls, err := links()
		if err != nil {
			return nil, fmt.Errorf("list the node's interfaces: %w", err)
		}
		addrs, err := addresses()
		if err != nil {
			return nil, fmt.Errorf("list the node's addresses: %w", err)
		}
		return interfaceAddresses(ls, addrs), nil
	})
}

func interfaceAddresses(links []netlink.Link, addrs []netlink.Addr) []Address {
	up := map[int]Link{}
	for _, l := range links {
		a := l.Attrs()
		if a.Flags&net.FlagUp == 0 {
			continue
		}
		// The kind is the link's type in the netlink package. For most links this is
		// IFLA_INFO_KIND, but the package derives some, such as the gre and vti kinds, from a
		// tunnel's local address. A link without a kind, such as a physical one or the loopback, is
		// a Device, and a tun is a Tuntap.
		kind := l.Type()
		switch l.(type) {
		case *netlink.Device:
			kind = ""
		case *netlink.Tuntap:
			kind = "tun"
		}
		up[a.Index] = Link{Name: a.Name, Loopback: a.Flags&net.FlagLoopback != 0, Kind: kind, MTU: a.MTU}
	}
	var found []Address
	for _, a := range addrs {
		link, ok := up[a.LinkIndex]
		if !ok || a.IPNet == nil {
			continue
		}
		// On point-to-point links, IFA_LOCAL is the node's address and Peer is that of the other
		// end.
		ip, ok := netip.AddrFromSlice(a.IP)
		if !ok || !usable(len(a.IP) == net.IPv6len, uint32(a.Flags)) {
			continue
		}
		found = append(found, Address{Interface: link.Name, IP: ip.Unmap(), Link: link})
	}
	return found
}

// usable reports whether an address with the flags may be registered. A tentative address may not,
// because its duplicate address detection has not finished or has failed. Deprecated addresses and
// temporary IPv6 privacy addresses may not either.
func usable(ipv6 bool, flags uint32) bool {
	unusable := uint32(unix.IFA_F_TENTATIVE | unix.IFA_F_DADFAILED | unix.IFA_F_DEPRECATED)
	// For IPv4 the same bit marks secondary addresses, which are usable.
	if ipv6 {
		unusable |= unix.IFA_F_TEMPORARY
	}
	return flags&unusable == 0
}

// RouteSource returns the source address the kernel picks for a connection to dst. It is the
// preferred source of the route to dst, as printed by ip route get.
func RouteSource(dst netip.Addr) (netip.Addr, error) {
	routes, err := netlink.RouteGet(dst.AsSlice())
	if err != nil {
		return netip.Addr{}, fmt.Errorf("the route to %s: %w", dst, err)
	}
	if len(routes) == 0 {
		return netip.Addr{}, fmt.Errorf("no route to %s", dst)
	}
	src, ok := netip.AddrFromSlice(routes[0].Src)
	if !ok {
		return netip.Addr{}, fmt.Errorf("the route to %s has no source address", dst)
	}
	return src.Unmap(), nil
}
