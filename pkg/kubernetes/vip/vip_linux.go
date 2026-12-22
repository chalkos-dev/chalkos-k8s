package vip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/chalkos-dev/chalkos-k8s/pkg/netdump"
)

// Address is a virtual IP on an interface.
type Address struct {
	IP        netip.Addr
	Interface string
}

func (a Address) String() string { return a.IP.String() + " on " + a.Interface }

// Add adds the address to its interface as a host address, /32 or /128. If the interface already
// had the address, added is false and the address's settings are renewed.
func Add(a Address) (added bool, err error) {
	ifi, err := net.InterfaceByName(a.Interface)
	if err != nil {
		return false, fmt.Errorf("add %s: %w", a, err)
	}
	addr := hostAddr(a.IP, ifi.Index)
	if a.IP.Is6() {
		// Skip duplicate address detection, because it would delay the address while the neighbours
		// still reach its previous node. The address is deprecated but valid: it answers, but
		// source address selection skips it. The node's own connections then never depend on an
		// address that moves to another node.
		addr.Flags = unix.IFA_F_NODAD
		addr.PreferedLft, addr.ValidLft = 0, infiniteLifetime
	}
	err = netlink.AddrAdd(nil, addr)
	if errors.Is(err, unix.EEXIST) {
		if err := netlink.AddrReplace(nil, addr); err != nil {
			return false, fmt.Errorf("add %s: %w", a, err)
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("add %s: %w", a, err)
	}
	return true, nil
}

// Remove removes the address from its interface. It is no error if the address or the interface
// does not exist. It is one if the interface cannot be looked up for another reason.
func Remove(a Address) error {
	link, err := netlink.LinkByName(a.Interface)
	if _, gone := errors.AsType[netlink.LinkNotFoundError](err); gone {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove %s: %w", a, err)
	}
	err = netlink.AddrDel(link, hostAddr(a.IP, link.Attrs().Index))
	if errors.Is(err, unix.EADDRNOTAVAIL) || errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove %s: %w", a, err)
	}
	return nil
}

// Present reports whether the address is on its interface. It is false if the interface does not
// exist.
func Present(a Address) (bool, error) {
	link, err := netlink.LinkByName(a.Interface)
	if _, gone := errors.AsType[netlink.LinkNotFoundError](err); gone {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for %s: %w", a, err)
	}
	addrs, err := netdump.Complete(func() ([]netlink.Addr, error) { return netlink.AddrList(link, netlink.FAMILY_ALL) })
	if err != nil {
		return false, fmt.Errorf("look for %s: %w", a, err)
	}
	return hasAddress(addrs, []netip.Addr{a.IP}), nil
}

// Held reports whether one of the node's interfaces has one of the addresses, in the form in which
// Add adds them. A process that does not manage the VIPs itself can use it to find out whether the
// node has them.
func Held(ips []netip.Addr) (bool, error) {
	return held(ips, func() ([]netlink.Addr, error) { return netlink.AddrList(nil, netlink.FAMILY_ALL) })
}

func held(ips []netip.Addr, list func() ([]netlink.Addr, error)) (bool, error) {
	addrs, err := netdump.Complete(list)
	if err != nil {
		return false, fmt.Errorf("list the node's addresses: %w", err)
	}
	return hasAddress(addrs, ips), nil
}

func hasAddress(addrs []netlink.Addr, ips []netip.Addr) bool {
	return slices.ContainsFunc(addrs, func(a netlink.Addr) bool {
		if a.IPNet == nil {
			return false
		}
		ip, ok := netip.AddrFromSlice(a.IP)
		return ok && slices.Contains(ips, ip.Unmap())
	})
}

// hostAddr returns ip as a host address, /32 or /128, on the interface with the index.
func hostAddr(ip netip.Addr, index int) *netlink.Addr {
	bits := ip.BitLen()
	return &netlink.Addr{IPNet: &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(bits, bits)}, LinkIndex: index}
}

// Announce tells the neighbours on the interface that the address is now on this node. For an IPv4
// address it sends a gratuitous ARP request, for an IPv6 address an unsolicited neighbour
// advertisement.
func Announce(a Address) error {
	ifi, err := net.InterfaceByName(a.Interface)
	if err != nil {
		return fmt.Errorf("announce %s: %w", a, err)
	}
	if len(ifi.HardwareAddr) != 6 {
		return fmt.Errorf("announce %s: the interface has no Ethernet address", a)
	}
	if a.IP.Is4() {
		err = sendARP(ifi, a.IP)
	} else {
		err = sendNA(ifi, a.IP)
	}
	if err != nil {
		return fmt.Errorf("announce %s: %w", a, err)
	}
	return nil
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// arpRequest returns a gratuitous ARP request, in which both the sender and the target are the
// address.
func arpRequest(mac net.HardwareAddr, ip netip.Addr) []byte {
	b := make([]byte, 28)
	binary.BigEndian.PutUint16(b[0:], 1)      // Ethernet
	binary.BigEndian.PutUint16(b[2:], 0x0800) // IPv4
	b[4], b[5] = 6, 4
	binary.BigEndian.PutUint16(b[6:], 1) // request
	copy(b[8:], mac)
	ip4 := ip.As4()
	copy(b[14:], ip4[:])
	copy(b[24:], ip4[:])
	return b
}

func sendARP(ifi *net.Interface, ip netip.Addr) error {
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, int(htons(unix.ETH_P_ARP)))
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	to := &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ARP), Ifindex: ifi.Index, Halen: 6}
	copy(to.Addr[:], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	return unix.Sendto(fd, arpRequest(ifi.HardwareAddr, ip), 0, to)
}

// neighbourAdvertisement returns an unsolicited neighbour advertisement for the address, with the
// override flag and the interface's Ethernet address. The kernel fills in the checksum.
func neighbourAdvertisement(mac net.HardwareAddr, ip netip.Addr) []byte {
	b := make([]byte, 32)
	b[0] = 136  // neighbour advertisement
	b[4] = 0x20 // override
	ip16 := ip.As16()
	copy(b[8:], ip16[:])
	b[24], b[25] = 2, 1 // target link-flavor address, 8 bytes
	copy(b[26:], mac)
	return b
}

func sendNA(ifi *net.Interface, ip netip.Addr) error {
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.IPPROTO_ICMPV6)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// Neighbours accept neighbour discovery only with a hop limit of 255.
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_MULTICAST_HOPS, 255); err != nil {
		return err
	}
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_MULTICAST_IF, ifi.Index); err != nil {
		return err
	}
	allNodes := &unix.SockaddrInet6{Addr: netip.MustParseAddr("ff02::1").As16(), ZoneId: uint32(ifi.Index)}
	return unix.Sendto(fd, neighbourAdvertisement(ifi.HardwareAddr, ip), 0, allNodes)
}

// infiniteLifetime is the lifetime of an address that never expires. This is the kernel's
// INFINITY_LIFE_TIME, with all 32 bits set. netlink stores lifetimes in an int, which is large
// enough on the 64-bit platforms chalkos is built for. On a 32-bit platform the constant would
// overflow and not compile.
const infiniteLifetime = 0xffffffff
