package vxlan

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/chalkos-dev/chalkos-k8s/pkg/netnstest"
)

// The test's network. The node forwards what arrives at in0 out of out0. sender0 and receiver0 are
// the other ends of these links.
var (
	receiverMAC = net.HardwareAddr{2, 0, 0, 0, 0, 2}
	senderMAC   = net.HardwareAddr{2, 0, 0, 0, 0, 1}
	// forwardedFamilies are the addresses of each family: a pod's, that of a host outside the pod
	// ranges, and that of a receiver in the source ranges of testRanges.
	forwardedFamilies = []struct{ pod, host, receiver netip.Addr }{
		{netip.MustParseAddr("10.244.0.5"), netip.MustParseAddr("10.1.0.2"), netip.MustParseAddr("10.2.0.2")},
		{netip.MustParseAddr("fd00:10:244::5"), netip.MustParseAddr("fd00:1::2"), netip.MustParseAddr("fd00:2::2")},
	}
)

// testRanges is a cluster file with the ranges of forwardedFamilies.
const testRanges = `{"ipFamilies":["ipv4","ipv6"],"podCIDRs":{"ipv4":"10.244.0.0/16","ipv6":"fd00:10:244::/56"},
	"flannel":{"vxlanSourceSubnets":["10.2.0.0/24","fd00:2::/64"]}}`

// TestForwardedVXLAN sends VXLAN through a node and checks what the node forwards with the table
// that Apply loads into the kernel. In a cluster with source ranges only the pods' VXLAN to these
// ranges is dropped. On a node in no cluster, which has no cluster file, all of it is, whoever sent
// it. Other packets always pass.
func TestForwardedVXLAN(t *testing.T) {
	if !netnstest.InNamespace(t) {
		return
	}
	for _, setting := range []string{"/proc/sys/net/ipv4/ip_forward", "/proc/sys/net/ipv6/conf/all/forwarding"} {
		if err := os.WriteFile(setting, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"link", "add", "in0", "type", "veth", "peer", "name", "sender0"},
		{"link", "add", "out0", "type", "veth", "peer", "name", "receiver0"},
		{"link", "set", "in0", "up"},
		{"link", "set", "sender0", "up"},
		{"link", "set", "out0", "up"},
		{"link", "set", "receiver0", "up"},
		{"addr", "add", "10.1.0.1/24", "dev", "in0"},
		{"addr", "add", "fd00:1::1/64", "dev", "in0", "nodad"},
		{"addr", "add", "10.2.0.1/24", "dev", "out0"},
		{"addr", "add", "fd00:2::1/64", "dev", "out0", "nodad"},
		{"route", "add", "10.244.0.0/16", "dev", "in0"},
		{"route", "add", "fd00:10:244::/56", "dev", "in0"},
		// Nobody answers for the receiver. Its MAC address is not receiver0's, so the kernel, which
		// has both ends of the link, does not take the packets in again.
		{"neigh", "add", "10.2.0.2", "lladdr", receiverMAC.String(), "dev", "out0", "nud", "permanent"},
		{"neigh", "add", "fd00:2::2", "lladdr", receiverMAC.String(), "dev", "out0", "nud", "permanent"},
	} {
		netnstest.IP(t, args...)
	}
	node, err := net.InterfaceByName("in0")
	if err != nil {
		t.Fatal(err)
	}
	received := netnstest.Capture(t, "receiver0")
	packets := 0
	// forwards reports whether the node forwards VXLAN from source to receiver. A packet to another
	// port follows it and must arrive, so a dropped packet is told from a slow or broken path.
	forwards := func(source, receiver netip.Addr) bool {
		t.Helper()
		packets++
		vxlan, other := fmt.Appendf(nil, "vxlan %d.", packets), fmt.Appendf(nil, "other %d.", packets)
		netnstest.Send(t, "sender0", udpFrame(node.HardwareAddr, source, receiver, vxlanPort, vxlan))
		netnstest.Send(t, "sender0", udpFrame(node.HardwareAddr, source, receiver, vxlanPort+1, other))
		arrived := false
		netnstest.Receive(t, received, fmt.Sprintf("the packet from %s to another port", source), func(frame []byte) bool {
			arrived = arrived || bytes.HasSuffix(frame, vxlan)
			return bytes.HasSuffix(frame, other)
		})
		return arrived
	}

	dir := t.TempDir()
	rule := Rule{LockFile: filepath.Join(dir, "lock"), ClusterFile: filepath.Join(dir, "cluster.json"), NFT: runNFT}
	for _, step := range []struct {
		name string
		// load changes the table from that of the step before.
		load      func() error
		pod, host bool
	}{
		{"without the table", func() error { return nil }, true, true},
		{"in a cluster", func() error {
			writeFile(t, rule.ClusterFile, testRanges)
			return rule.Apply("")
		}, false, true},
		{"in no cluster", func() error {
			if err := os.Remove(rule.ClusterFile); err != nil {
				return err
			}
			return rule.Apply("")
		}, false, false},
	} {
		if err := step.load(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		for _, family := range forwardedFamilies {
			if got := forwards(family.pod, family.receiver); got != step.pod {
				t.Errorf("%s: forwarded a pod's VXLAN from %s: %v, want %v", step.name, family.pod, got, step.pod)
			}
			if got := forwards(family.host, family.receiver); got != step.host {
				t.Errorf("%s: forwarded VXLAN from %s: %v, want %v", step.name, family.host, got, step.host)
			}
		}
	}
}

// udpFrame returns an Ethernet frame to the MAC address with a UDP packet. The UDP checksum is
// left out, because a node that forwards a packet does not check it.
func udpFrame(to net.HardwareAddr, source, destination netip.Addr, port uint16, payload []byte) []byte {
	udp := binary.BigEndian.AppendUint16(nil, port)
	udp = binary.BigEndian.AppendUint16(udp, port)
	udp = binary.BigEndian.AppendUint16(udp, uint16(8+len(payload)))
	udp = append(udp, 0, 0)
	udp = append(udp, payload...)

	var header []byte
	etherType := uint16(unix.ETH_P_IPV6)
	if source.Is4() {
		etherType = unix.ETH_P_IP
		header = []byte{0x45, 0}
		header = binary.BigEndian.AppendUint16(header, uint16(20+len(udp)))
		// No fragment, 64 hops, and the checksum, which is set below.
		header = append(header, 0, 0, 0, 0, 64, unix.IPPROTO_UDP, 0, 0)
	} else {
		header = []byte{0x60, 0, 0, 0}
		header = binary.BigEndian.AppendUint16(header, uint16(len(udp)))
		header = append(header, unix.IPPROTO_UDP, 64)
	}
	header = append(header, source.AsSlice()...)
	header = append(header, destination.AsSlice()...)
	if source.Is4() {
		binary.BigEndian.PutUint16(header[10:], headerChecksum(header))
	}

	frame := append(bytes.Clone(to), senderMAC...)
	frame = binary.BigEndian.AppendUint16(frame, etherType)
	frame = append(frame, header...)
	return append(frame, udp...)
}

// headerChecksum returns the checksum of an IPv4 header whose checksum field is zero.
func headerChecksum(header []byte) uint16 {
	var sum uint32
	for i := 0; i < len(header); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(header[i:]))
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}
