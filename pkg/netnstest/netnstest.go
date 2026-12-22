// Package netnstest runs a test in its own user and network namespace. There the test can add
// interfaces, addresses and routes and send raw frames without changing the host's.
package netnstest

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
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
