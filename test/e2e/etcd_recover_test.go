package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/chalkos-dev/chalkos/pkg/lab"
	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"

	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
)

// lostNodes are the control planes that TestKubernetesEtcdRecover loses. cp1 is left.
var lostNodes = []string{"cp2", "cp3"}

// etcdRecovery is the lab of TestKubernetesEtcdRecover, the cluster of TestKubernetesHA.
type etcdRecovery struct {
	*haCluster
	// clusterID is the ID of the cluster's etcd after the bring-up. It must not change.
	clusterID string
}

// TestKubernetesEtcdRecover proves that chalkctl k8s etcd-recover brings back a cluster with only
// one control plane left, and that the lost ones can join it again once they are reinstalled. It
// brings up the cluster of TestKubernetesHA and writes a ConfigMap. Then cp3 and cp2 lose their
// power for good.
//
// While two control planes run, etcd has its quorum and the command must refuse. It must also
// refuse a list of lost members that leaves one out. Before the recovery cp1 is reset, so its
// kubelet has not reached an API server since its start. Such a kubelet does not stop a static pod
// whose manifest is gone.
//
// The recovery runs in the agent's real sandbox, which no other check covers. Afterwards etcd has
// cp1 as its only member, with the same cluster ID and data. Then cp2 and cp3 get empty disks and
// TPMs, are installed again and join.
//
// The test runs each night and not with a pull request's e2e label, because three VMs take long.
func TestKubernetesEtcdRecover(t *testing.T) {
	c := &etcdRecovery{haCluster: startHA(t)}
	for _, phase := range []struct {
		name string
		run  func(*testing.T)
	}{{"bring-up", c.bringUp}, {"quorum", c.refusedWithQuorum}, {"lost-members", c.refusedLostMembers},
		{"reset", c.resetLast}, {"recover", c.recoverLast}, {"reinstall", c.reinstall}, {"rejoin", c.rejoin}} {
		if !t.Run(phase.name, phase.run) {
			return
		}
	}
}

// bringUp brings the cluster up like TestKubernetesHA, writes the ConfigMap and notes the ID of
// etcd's cluster.
func (c *etcdRecovery) bringUp(t *testing.T) {
	c.haCluster.bringUp(t)
	if t.Failed() {
		return
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: keptConfigMap}, Data: map[string]string{"kept": keptValue}}
	if _, err := c.clients["cp1"].CoreV1().ConfigMaps("default").Create(t.Context(), configMap, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// etcd may have accepted the write without cp1. A read through cp1's API server waits until cp1's
	// member has it.
	c.checkConfigMap(t, "cp1")
	c.clusterID = c.etcdClusterID(t, "cp1")
	t.Logf("etcd's cluster ID is %s", c.clusterID)
}

// keptConfigMap is the ConfigMap in the namespace default that must survive the recovery, and
// keptValue its value.
const (
	keptConfigMap = "before-the-loss"
	keptValue     = "written with three control planes"
)

// checkConfigMap waits until the node's API server returns the ConfigMap with its value.
func (c *etcdRecovery) checkConfigMap(t *testing.T, node string) {
	t.Helper()
	labtest.WaitFor(t, 5*time.Minute, "the ConfigMap from the API server of "+node, func() error {
		configMap, err := c.clients[node].CoreV1().ConfigMaps("default").Get(t.Context(), keptConfigMap, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if got := configMap.Data["kept"]; got != keptValue {
			return fmt.Errorf("the ConfigMap holds %q, want %q", got, keptValue)
		}
		return nil
	})
}

// etcdVoter matches the line of chalkctl status about a node whose etcd member is a voter, with the
// ID of its cluster.
var etcdVoter = regexp.MustCompile(`etcd: voter, (?:leader, )?cluster ([0-9a-f]+)`)

// etcdClusterID returns the ID of the etcd cluster in which the node is a voter, from its status.
func (c *etcdRecovery) etcdClusterID(t *testing.T, node string) string {
	t.Helper()
	var id string
	labtest.WaitFor(t, 3*time.Minute, node+" as an etcd voter in its status", func() error {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "status", node)
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		match := etcdVoter.FindStringSubmatch(out)
		if match == nil {
			return errors.New(out)
		}
		id = match[1]
		return nil
	})
	return id
}

// etcdRecover runs chalkctl k8s etcd-recover on cp1 with the lost members. While the hook answers
// RETRY, chalkctl asks again for limit at most.
func (c *etcdRecovery) etcdRecover(t *testing.T, limit time.Duration, lost ...string) (string, error) {
	t.Helper()
	// chalkctl should end first, so that its output says what it was waiting for.
	ctx, cancel := context.WithTimeout(t.Context(), limit+time.Minute)
	defer cancel()
	return labtest.ChalkctlAtContext(ctx, t, nil, c.file, "k8s", "etcd-recover", "--cluster", clusterName,
		"--node", "cp1", "--lost", strings.Join(lost, ","), "--timeout", limit.String())
}

// refusedWithQuorum turns cp3 off. cp1 and cp2 still have a quorum, so the recovery must be
// refused. --lost names every other member, so the quorum has to be the reason.
func (c *etcdRecovery) refusedWithQuorum(t *testing.T) {
	c.Nodes["cp3"].VM.Stop()
	out, err := c.etcdRecover(t, 3*time.Minute, lostNodes...)
	if err == nil || !strings.Contains(out, "denied it: k8s/QUORUM: ") {
		t.Fatalf("etcd-recover while cp1 and cp2 run: %v, want it denied with QUORUM\n%s", err, out)
	}
	c.checkConfigMap(t, "cp1")
	if id := c.etcdClusterID(t, "cp1"); id != c.clusterID {
		t.Errorf("etcd's cluster ID is %s after a refused recovery, want %s", id, c.clusterID)
	}
}

// refusedLostMembers turns cp2 off too. etcd has no quorum any more, but the recovery must be
// refused as long as --lost leaves cp3 out.
func (c *etcdRecovery) refusedLostMembers(t *testing.T) {
	c.Nodes["cp2"].VM.Stop()
	// For a moment cp1's etcd still takes the last leader for alive, and its API server still calls
	// itself ready. The refusal then has another reason.
	labtest.WaitFor(t, 5*time.Minute, "a refusal with LOST_MEMBERS", func() error {
		out, err := c.etcdRecover(t, 3*time.Minute, "cp2")
		if err == nil {
			t.Fatalf("etcd-recover recovered etcd although --lost leaves cp3 out:\n%s", out)
		}
		if !strings.Contains(out, "denied it: k8s/LOST_MEMBERS: ") || !strings.Contains(out, "--lost cp2,cp3") {
			return fmt.Errorf("etcd-recover --lost cp2: %w\n%s", err, out)
		}
		return nil
	})
}

// resetLast resets cp1 and waits until its chalkd answers. Its etcd starts without a quorum, so its
// API server does not become ready, and its kubelet cannot read its pods from one.
func (c *etcdRecovery) resetLast(t *testing.T) {
	if err := c.Nodes["cp1"].VM.Reset(); err != nil {
		t.Fatal(err)
	}
	labtest.WaitForNode(t, c.Nodes["cp1"], "cp1")
}

// recoverLast recovers etcd on cp1. Afterwards etcd has the same cluster ID and data, cp1 is its
// only voter and holds the VIP, and etcd runs without --force-new-cluster.
func (c *etcdRecovery) recoverLast(t *testing.T) {
	start := time.Now()
	out, err := c.etcdRecover(t, 10*time.Minute, lostNodes...)
	if err != nil {
		t.Fatalf("etcd-recover: %v\n%s", err, out)
	}
	t.Logf("the recovery took %v", time.Since(start).Round(time.Second))
	if want := "etcd " + c.clusterID + " runs on cp1 alone; removed cp2 and cp3"; !strings.Contains(out, want) {
		t.Errorf("etcd-recover did not print %q:\n%s", want, out)
	}

	c.checkConfigMap(t, "cp1")
	if id := c.etcdClusterID(t, "cp1"); id != c.clusterID {
		t.Errorf("etcd's cluster ID is %s after the recovery, want %s", id, c.clusterID)
	}
	out, err = labtest.ChalkctlAt(t, nil, c.file, "node", "hook", "cp1", "etcd-members")
	if err != nil || !strings.Contains(out, "members: 1") {
		t.Errorf("etcd-members on cp1: %v\n%s", err, out)
	}
	if holder := c.holder(t); holder != "cp1" {
		t.Errorf("%s holds the VIP, want cp1", holder)
	}
	labtest.WaitFor(t, 5*time.Minute, "cp1 Ready", func() error { return nodesReady(t.Context(), c.clients["cp1"], "cp1") })
	labtest.WaitFor(t, 3*time.Minute, "etcd without --"+knode.ForceNewClusterFlag, func() error {
		return etcdNotForced(t.Context(), c.clients["cp1"], "cp1")
	})
}

// etcdNotForced checks that etcd runs without --force-new-cluster on the node. With the flag, each
// restart of etcd would remove the members that joined since. The mirror pod may be older than the
// running container, so the container's log has to show it too. etcd logs its settings when it
// starts.
func etcdNotForced(ctx context.Context, cs kubernetes.Interface, node string) error {
	pods := cs.CoreV1().Pods(metav1.NamespaceSystem)
	name := "etcd-" + node
	pod, err := pods.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	for _, container := range pod.Spec.Containers {
		if command := strings.Join(container.Command, " "); strings.Contains(command, knode.ForceNewClusterFlag) {
			return fmt.Errorf("the pod %s runs %s", name, command)
		}
	}
	logs, err := pods.GetLogs(name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if err != nil {
		return err
	}
	if setting := `"` + knode.ForceNewClusterFlag + `":false`; !bytes.Contains(logs, []byte(setting)) {
		return fmt.Errorf("the log of %s has no %s; it starts with\n%s", name, setting, logs[:min(len(logs), 4096)])
	}
	return nil
}

// maintenanceFingerprint matches the line that chalkd prints on the console in maintenance mode.
var maintenanceFingerprint = regexp.MustCompile(`maintenance mode.*certificate fingerprint ([0-9a-f]{64})`)

// reinstall gives cp2 and cp3 new machines and installs them. chalklab has no command for that, so
// the test replaces the state of their VMs itself. It does so for both before chalklab start, which
// starts every stopped VM. Neither may start from its old disk.
//
// As at the lab's creation, the VMs boot the node's image and chalkctl installs it in place. An
// install by the installer with --wipe-disk is not covered.
func (c *etcdRecovery) reinstall(t *testing.T) {
	for _, name := range lostNodes {
		c.replaceMachine(t, name)
	}
	if out, err := labtest.RunChalklab(t, "start"); err != nil {
		t.Fatalf("chalklab start: %v\n%s", err, out)
	}
	for _, name := range lostNodes {
		c.install(t, name)
	}
	// Both reboot after the install. chalkctl config apply waits for a node that refuses the
	// connection, but fails if a call to it runs into its timeout, as it can during a reboot.
	for _, name := range lostNodes {
		labtest.WaitForNode(t, c.Nodes[name], name)
	}
}

// replaceMachine replaces the directory of the node's stopped VM, which holds its disk, its TPM's
// state, its firmware variables and its console's log. The new directory has only a new disk on the
// node's signed image, as chalklab create makes it. The VM's start creates the rest.
func (c *etcdRecovery) replaceMachine(t *testing.T, name string) {
	t.Helper()
	record := c.Lab.Lab
	node, err := record.Node(name)
	if err != nil {
		t.Fatal(err)
	}
	config := record.VMConfig(node)
	if lab.Running(config) {
		t.Fatalf("the VM of %s still runs", name)
	}
	if err := os.RemoveAll(config.Dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(config.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(record.Dir, "images", name+".raw")
	if err := lab.CreateOverlay(t.Context(), image, record.DiskPath(node, 0), node.Disks[0].Size); err != nil {
		t.Fatalf("a new disk for %s: %v", name, err)
	}
}

// install waits until the node's new VM is in maintenance mode and installs the node with the
// fingerprint that its console shows. The console's log is new too, so it has no older one.
func (c *etcdRecovery) install(t *testing.T, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	node, err := c.Lab.Lab.Node(name)
	if err != nil {
		t.Fatal(err)
	}
	console, stop, err := lab.FollowConsole(c.Lab.Lab.VMConfig(node).ConsolePath())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	match, err := console.WaitFor(ctx, maintenanceFingerprint)
	if err != nil {
		t.Fatalf("%s did not come up in maintenance mode: %v", name, err)
	}
	// The forwarded port accepts connections before chalkd does.
	if _, err := labtest.ChalkdInfo(c.Nodes[name], 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	out, err := labtest.ChalkctlAt(t, nil, c.file, "install", name, "--cluster", clusterName, "--fingerprint", match[1])
	if err != nil {
		t.Fatalf("install %s: %v\n%s", name, err, out)
	}
}

// rejoin brings cp2 and cp3 back with one chalkctl config apply. Both join cp1's etcd as new
// members and get its data.
func (c *etcdRecovery) rejoin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	start := time.Now()
	out, err := labtest.ChalkctlAtContext(ctx, t, nil, c.file, "config", "apply", "--cluster", clusterName)
	if err != nil {
		t.Fatalf("config apply --cluster %s: %v\n%s", clusterName, err, out)
	}
	t.Logf("the rejoin took %v", time.Since(start).Round(time.Second))
	for _, name := range lostNodes {
		if want := "join " + name + ": joined"; !strings.Contains(out, want) {
			t.Errorf("config apply did not print %q:\n%s", want, out)
		}
	}
	labtest.WaitFor(t, 5*time.Minute, "every control plane Ready", func() error { return nodesReady(ctx, c.clients["cp1"], haNodes...) })
	c.checkHealthy(t)
	for _, name := range haNodes {
		c.checkConfigMap(t, name)
		if id := c.etcdClusterID(t, name); id != c.clusterID {
			t.Errorf("etcd's cluster ID on %s is %s, want %s", name, id, c.clusterID)
		}
	}
}
