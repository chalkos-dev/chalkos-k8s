package nodeip

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/chalkos-dev/chalkos-k8s/pkg/netnstest"
)

func TestUsable(t *testing.T) {
	for _, c := range []struct {
		ipv6  bool
		flags uint32
		want  bool
	}{
		{false, 0, true},
		{true, unix.IFA_F_PERMANENT, true},
		{true, unix.IFA_F_NODAD, true},
		{true, unix.IFA_F_TENTATIVE, false},
		{true, unix.IFA_F_DADFAILED, false},
		{true, unix.IFA_F_DEPRECATED, false},
		{false, unix.IFA_F_DEPRECATED, false},
		{true, unix.IFA_F_TEMPORARY, false},
		// A secondary IPv4 address has the bit that means temporary for IPv6.
		{false, unix.IFA_F_SECONDARY, true},
	} {
		if got := usable(c.ipv6, c.flags); got != c.want {
			t.Errorf("usable(%v, %#x) = %v, want %v", c.ipv6, c.flags, got, c.want)
		}
	}
}

// The system's addresses do not include those of interfaces that are down, or tentative and
// deprecated ones. Secondary IPv4 addresses are included. For a point-to-point address, the node's
// own end is returned.
func TestSystemAddressesOfNamespace(t *testing.T) {
	if !netnstest.InNamespace(t) {
		return
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"link", "add", "eth0", "type", "dummy"},
		{"link", "set", "eth0", "addrgenmode", "none"},
		{"addr", "add", "10.0.2.15/24", "dev", "eth0"},
		{"addr", "add", "10.0.2.16/24", "dev", "eth0"},
		{"addr", "add", "10.0.2.17/32", "peer", "203.0.113.1/32", "dev", "eth0"},
		{"addr", "add", "2001:db8::15/64", "dev", "eth0", "nodad"},
		{"addr", "add", "2001:db8::18/64", "dev", "eth0", "nodad", "preferred_lft", "0"},
		{"link", "set", "eth0", "up"},
		{"link", "add", "down0", "type", "dummy"},
		{"addr", "add", "192.168.1.5/24", "dev", "down0"},
		// Duplicate address detection waits for a carrier. This link has none, so the address stays
		// tentative.
		{"link", "add", "v0", "type", "veth", "peer", "name", "v1"},
		{"link", "set", "v0", "up"},
		{"addr", "add", "2001:db8:1::16/64", "dev", "v0"},
	} {
		netnstest.IP(t, args...)
	}
	addrs, err := SystemAddresses()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range addrs {
		got = append(got, a.String())
	}
	want := []string{"127.0.0.1 on lo", "::1 on lo", "10.0.2.15 on eth0", "10.0.2.16 on eth0", "10.0.2.17 on eth0", "2001:db8::15 on eth0"}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("addresses %v, want %v", got, want)
	}
}

// The links of the system's addresses show which interface is the loopback and which is a dummy,
// with its MTU.
func TestSystemAddressLinks(t *testing.T) {
	if !netnstest.InNamespace(t) {
		return
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"link", "add", "bgp0", "mtu", "1450", "type", "dummy"},
		{"addr", "add", "192.168.200.12/32", "dev", "bgp0"},
		{"addr", "add", "fd00:200::12/128", "dev", "bgp0", "nodad"},
		{"link", "set", "bgp0", "up"},
	} {
		netnstest.IP(t, args...)
	}
	addrs, err := SystemAddresses()
	if err != nil {
		t.Fatal(err)
	}
	links := map[string]Link{}
	for _, a := range addrs {
		links[a.IP.String()] = a.Link
	}
	for ip, want := range map[string]Link{
		"127.0.0.1":      {Name: "lo", Loopback: true, MTU: 65536},
		"192.168.200.12": {Name: "bgp0", Kind: "dummy", MTU: 1450},
		"fd00:200::12":   {Name: "bgp0", Kind: "dummy", MTU: 1450},
	} {
		if links[ip] != want {
			t.Errorf("link of %s %+v, want %+v", ip, links[ip], want)
		}
	}
}

// A route's source is the interface's primary address, and never a deprecated IPv6 address. If the
// route has a preferred source, as with networkd's preferredSource, that is used.
func TestRouteSource(t *testing.T) {
	if !netnstest.InNamespace(t) {
		return
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"link", "add", "eth0", "type", "dummy"},
		{"link", "set", "eth0", "addrgenmode", "none"},
		{"addr", "add", "10.0.2.15/24", "dev", "eth0"},
		{"addr", "add", "10.0.2.16/24", "dev", "eth0"},
		{"addr", "add", "2001:db8::15/64", "dev", "eth0", "nodad", "preferred_lft", "0"},
		{"addr", "add", "2001:db8::16/64", "dev", "eth0", "nodad"},
		{"link", "add", "node0", "type", "dummy"},
		{"addr", "add", "10.0.9.11/32", "dev", "node0"},
		{"link", "set", "eth0", "up"},
		{"link", "set", "node0", "up"},
		{"route", "add", "10.0.3.0/24", "dev", "eth0", "src", "10.0.9.11"},
	} {
		netnstest.IP(t, args...)
	}
	for dst, want := range map[string]string{
		"10.0.2.20":    "10.0.2.15",
		"2001:db8::20": "2001:db8::16",
		"10.0.3.20":    "10.0.9.11",
	} {
		src, err := RouteSource(netip.MustParseAddr(dst))
		if err != nil || src.String() != want {
			t.Errorf("RouteSource(%s) = %v, %v; want %s", dst, src, err, want)
		}
	}
	if _, err := RouteSource(netip.MustParseAddr("192.0.2.1")); err == nil {
		t.Error("found a source for an address the namespace has no route to")
	}
}

func TestSystemAddresses(t *testing.T) {
	addrs, err := SystemAddresses()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if a.Interface == "" || !a.IP.IsValid() {
			t.Errorf("address %+v", a)
		}
	}
}

func TestInterruptedNodeAddresses(t *testing.T) {
	device := func(index int, name string) netlink.Link {
		return &netlink.Device{LinkAttrs: netlink.LinkAttrs{Index: index, Name: name, Flags: net.FlagUp}}
	}
	links := []netlink.Link{device(1, "eth1"), device(2, "eth0")}
	addrs := []netlink.Addr{
		{LinkIndex: 1, IPNet: &net.IPNet{IP: net.ParseIP("192.0.2.2").To4()}},
		{LinkIndex: 2, IPNet: &net.IPNet{IP: net.ParseIP("192.0.2.1").To4()}},
	}
	for _, tc := range []struct {
		name                 string
		linkErr, addrErr     error
		wantLinks, wantAddrs int
		wantErr              error
	}{
		{"partial links", netlink.ErrDumpInterrupted, nil, 2, 1, nil},
		{"partial addresses", nil, netlink.ErrDumpInterrupted, 2, 2, nil},
		{"persistent interruption", nil, netlink.ErrDumpInterrupted, 3, 3, netlink.ErrDumpInterrupted},
		{"permission denied", unix.EPERM, nil, 1, 0, unix.EPERM},
		{"address failure", nil, unix.EIO, 1, 1, unix.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l, a int
			got, err := systemAddresses(func() ([]netlink.Link, error) {
				l++
				if l == 1 && tc.linkErr != nil {
					return links[:1], tc.linkErr
				}
				return links, nil
			}, func() ([]netlink.Addr, error) {
				a++
				if tc.addrErr != nil && (a == 1 || tc.wantErr != nil) {
					return addrs[:1], tc.addrErr
				}
				return addrs, nil
			})
			if l != tc.wantLinks || a != tc.wantAddrs || !errors.Is(err, tc.wantErr) {
				t.Fatalf("got %d link and %d address reads, error %v", l, a, err)
			}
			if err != nil {
				if got != nil {
					t.Fatalf("partial results %v", got)
				}
				return
			}
			picked, err := (Selector{}).Select(got)
			if err != nil || len(picked) != 1 || picked[0].IP.String() != "192.0.2.1" {
				t.Fatalf("selected %v, %v", picked, err)
			}
		})
	}
}
