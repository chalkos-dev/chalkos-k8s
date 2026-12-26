package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// rebootCalledOff stops the reboot of the VIP's holder after vip-release. The node must be
// schedulable again and take part in the VIP election again at once, not only when the ten minutes
// of its stand-down have passed. To show that, the test lets the other two control planes stand
// down, so that only this node can take the VIP.
func (c *haCluster) rebootCalledOff(t *testing.T) {
	ctx := t.Context()
	target := c.holder(t)
	index := slices.Index(haNodes, target)
	cs := c.clients[haNodes[(index+1)%len(haNodes)]]
	before, err := cs.CoreV1().Nodes().Get(ctx, target, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := c.stopAfterVIPRelease(t, target)
	for _, line := range []string{
		"afterReboot action uncordon on ",
		target + " released etcd's restart reservation",
		"afterReboot action vip-resume on " + target + `: OK "takes part in the VIP election again"`,
	} {
		if !strings.Contains(out, line) {
			t.Errorf("the stopped reboot of %s did not print %q:\n%s", target, line, out)
		}
	}

	// The standby goes first, so that it does not take the VIP over from the holder.
	holder := c.holder(t)
	others := []string{holder}
	for _, name := range haNodes {
		if name != target && name != holder {
			others = slices.Insert(others, 0, name)
		}
	}
	hook := func(node, name, want string) {
		t.Helper()
		out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "hook", node, name)
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%s on %s did not answer %q: %v\n%s", name, node, want, err, out)
		}
	}
	for _, name := range others {
		want := "it held no VIPs"
		if name == holder {
			want = "released the VIPs"
		}
		hook(name, "vip-release", want)
	}
	labtest.WaitFor(t, time.Minute, target+" holding the VIP again", func() error {
		if holders := c.holders(t); !slices.Equal(holders, []string{target}) {
			return fmt.Errorf("VIP holders %v", holders)
		}
		return nil
	})
	for _, name := range others {
		hook(name, "vip-resume", "takes part in the VIP election again")
	}

	after, err := cs.CoreV1().Nodes().Get(ctx, target, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after.Spec.Unschedulable {
		t.Errorf("%s is still cordoned", target)
	}
	if before.Status.NodeInfo.BootID != after.Status.NodeInfo.BootID {
		t.Errorf("%s rebooted, although its reboot was called off", target)
	}
}

// drained matches the line with the drain's OK. A drain that answers RETRY is called again, and
// chalkctl prints a line for each such answer too.
var drained = regexp.MustCompile(`beforeReboot action drain on \S+: OK `)

// stopAfterVIPRelease runs chalkctl node reboot for target, which holds the VIP, and ends it with
// SIGTERM once another node holds the VIP and before the reboot. SIGTERM has the effect of a second
// Ctrl-C. The first one would only stop the run after this node. It returns what chalkctl printed.
//
// A signal sent once the answer of vip-release appears could come too late. chalkctl therefore
// prints to a pipe with room for a single line, and the test leaves the drain's OK in there.
// chalkctl then calls vip-release and waits until it can print the answer. The test reads on only
// after it sent the signal, so chalkctl has the signal before it goes on. Before the reboot it
// would still have to ask for etcd's quorum again.
//
// The VIP can move just before chalkctl has the answer of vip-release. The signal then ends that
// call. chalkctl undoes the same steps in both cases, but does not print the answer.
func (c *haCluster) stopAfterVIPRelease(t *testing.T, target string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("CHALKLAB_CHALKCTL"), "node", "reboot", target, "--file", c.file, "--secrets", os.Getenv("CHALKLAB_SECRETS"))
	lines, stdout, err := newLinePipe()
	if err != nil {
		t.Fatal(err)
	}
	defer lines.Close()
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	err = cmd.Start()
	stdout.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		// Without effect if the test got as far as waiting for chalkctl itself.
		cancel()
		_ = cmd.Wait()
		t.Logf("chalkctl node reboot %s, which the test stops:\n%s%s", target, &out, &stderr)
	}()
	if err := readLinesBefore(lines, &out, drained); err != nil {
		t.Fatalf("chalkctl node reboot %s did not drain the node: %v", target, err)
	}
	labtest.WaitFor(t, 2*time.Minute, "another node holding the VIP of "+target, func() error {
		if holders := c.holders(t); len(holders) != 1 || holders[0] == target {
			return fmt.Errorf("VIP holders %v", holders)
		}
		return nil
	})
	if err := cmd.Process.Signal(unix.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// A read with less room than a line would lose the rest of it.
	line := make([]byte, os.Getpagesize())
	for {
		size, err := lines.Read(line)
		out.Write(line[:size])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// chalkctl exits with 130 if a signal ended it.
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 130 {
		t.Fatalf("chalkctl node reboot %s was not stopped by the signal: %v", target, err)
	}
	return out.String()
}

// newLinePipe returns the ends of a pipe that holds a single write. The next write waits until the
// first one was read.
func newLinePipe() (read, write *os.File, err error) {
	var ends [2]int
	// With O_DIRECT each write takes a page of the pipe of its own, and the pipe has only one.
	if err := unix.Pipe2(ends[:], unix.O_CLOEXEC|unix.O_DIRECT); err != nil {
		return nil, nil, err
	}
	read, write = os.NewFile(uintptr(ends[0]), "read end"), os.NewFile(uintptr(ends[1]), "write end")
	if _, err := unix.FcntlInt(write.Fd(), unix.F_SETPIPE_SZ, os.Getpagesize()); err != nil {
		read.Close()
		write.Close()
		return nil, nil, err
	}
	return read, write, nil
}

// readLinesBefore moves the lines in a pipe of newLinePipe to out until one matches last, and
// leaves that one in the pipe. It fails if the writer ends first.
func readLinesBefore(pipe *os.File, out *bytes.Buffer, last *regexp.Regexp) error {
	copied, copies, err := os.Pipe()
	if err != nil {
		return err
	}
	defer copied.Close()
	defer copies.Close()
	line := make([]byte, os.Getpagesize())
	for {
		// tee copies the line and leaves it in the pipe.
		size, err := unix.Tee(int(pipe.Fd()), int(copies.Fd()), len(line), 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("tee: %w", err)
		}
		if size == 0 {
			return fmt.Errorf("it ended without printing a line that matches %#q", last)
		}
		if _, err := io.ReadFull(copied, line[:size]); err != nil {
			return err
		}
		if last.Match(line[:size]) {
			return nil
		}
		taken, err := pipe.Read(line)
		if err != nil {
			return err
		}
		out.Write(line[:taken])
	}
}
