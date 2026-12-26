// Package netnstest runs a test in its own user and network namespace. There the test can add
// interfaces, addresses, routes and nftables tables, and send and capture raw frames, without
// changing the host's.
package netnstest

import (
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// InNamespace reports whether the test runs in its own user and network namespace. If not, it runs
// the test again as root of a new one and returns false.
func InNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv("CHALKOS_K8S_TEST_NETNS") == "1" {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "CHALKOS_K8S_TEST_NETNS=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	t.Logf("in a new network namespace:\n%s", out)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return false
}

// IP runs ip with args and fails the test if the command fails.
func IP(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
		t.Fatalf("ip %v: %v\n%s", args, err, out)
	}
}

// Capture opens a socket that receives the frames arriving at the interface.
func Capture(t *testing.T, iface string) int {
	t.Helper()
	fd := packetSocket(t, iface)
	timeout := unix.NsecToTimeval((5 * time.Second).Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout); err != nil {
		t.Fatal(err)
	}
	return fd
}

// Receive returns the first frame that match accepts, from a socket of Capture. The test fails when
// no frame at all arrives for five seconds, and what names the missing frame there.
func Receive(t *testing.T, fd int, what string, match func(frame []byte) bool) []byte {
	t.Helper()
	buf := make([]byte, 2048)
	for {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
		if match(buf[:n]) {
			return slices.Clone(buf[:n])
		}
	}
}

// Send sends the Ethernet frame out of the interface.
func Send(t *testing.T, iface string, frame []byte) {
	t.Helper()
	fd := packetSocket(t, iface)
	if _, err := unix.Write(fd, frame); err != nil {
		t.Fatalf("send a frame out of %s: %v", iface, err)
	}
}

// packetSocket opens a socket for the frames of the interface. It is closed when the test ends.
func packetSocket(t *testing.T, iface string) int {
	t.Helper()
	ifi, err := net.InterfaceByName(iface)
	if err != nil {
		t.Fatal(err)
	}
	// The kernel takes the protocol in network byte order.
	protocol := binary.NativeEndian.Uint16(binary.BigEndian.AppendUint16(nil, unix.ETH_P_ALL))
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, int(protocol))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if err := unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: protocol, Ifindex: ifi.Index}); err != nil {
		t.Fatal(err)
	}
	return fd
}
