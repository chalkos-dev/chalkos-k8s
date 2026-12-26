package e2e

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// haLab is the metadata.name of ha-lab.yaml.
const haLab = "k8s-ha"

// haVIP is the API server's virtual address in ha/k8s.yaml. One control plane holds it at a time.
const haVIP = "192.168.100.10"

// haNodes are the control planes of ha.yaml.
var haNodes = []string{"cp1", "cp2", "cp3"}

// haCluster is the lab of TestKubernetesHA.
type haCluster struct {
	*labtest.Lab
	// file is the lab's cluster file.
	file string
	// apiPorts are the host's ports that are forwarded to each node's API server. clients has a
	// cluster-admin client of each API server, set by bringUp. A node's client fails while the node
	// reboots, so the test then uses another node's.
	apiPorts map[string]int
	clients  map[string]kubernetes.Interface
}

// TestKubernetesHA proves that the API server stays reachable at its VIP while control planes
// reboot and while one is removed. It brings up a cluster of three control planes behind a VIP,
// rotates its Kubernetes CAs and reboots each control plane in turn. The VIP's holder reboots first
// as long as it has not rebooted yet, so that the VIP moves. At the end it removes the VIP's
// holder.
//
// During each reboot and the removal, a pod on a node that stays up probes the API server's /readyz
// at the VIP. The longest gap must stay within vipGap.
//
// The test runs each night and not with a pull request's e2e label, because three VMs take long.
func TestKubernetesHA(t *testing.T) {
	c := startHA(t)
	for _, phase := range []struct {
		name string
		run  func(*testing.T)
	}{{"bring-up", c.bringUp}, {"rotate-cas", c.rotateCAs}, {"rolling-reboot", c.rollingReboot}, {"remove-holder", c.removeHolder}} {
		if !t.Run(phase.name, phase.run) {
			return
		}
	}
}

// startHA boots cp1, cp2 and cp3, control planes of 1536 MiB each, the way startCluster does.
func startHA(t *testing.T) *haCluster {
	t.Helper()
	labtest.RequireEnv(t, "CHALKLAB_CHALKLAB", "CHALKLAB_CHALKCTL", "CHALKLAB_SECRETS", "CHALKLAB_FIXTURES", "CHALKOS_K8S_IMAGE_DIR", "CHALKLAB_K8S_IMAGES")
	dir := labtest.VMDir(t)
	labSecrets(t, filepath.Join(fixtures, "ha.yaml"))
	forward := registryGuest + "=" + startRegistry(t)
	labtest.StartNTP(t)
	l := labtest.StartLab(t, dir, haLab, filepath.Join(fixtures, "ha-lab.yaml"), "--guest-forward", forward)
	c := &haCluster{Lab: l, file: filepath.Join(l.State, "chalkos.yaml"), apiPorts: map[string]int{}, clients: map[string]kubernetes.Interface{}}
	for _, n := range l.Lab.Nodes {
		for _, f := range n.Forwards {
			if f.Guest == apiServerPort {
				c.apiPorts[n.Name] = f.Host
			}
		}
	}
	for _, name := range haNodes {
		if c.apiPorts[name] == 0 {
			t.Fatalf("the lab forwards no port to %s's API server, port %d", name, apiServerPort)
		}
	}
	return c
}

// bringUp brings the cluster up with chalkctl config apply. One control plane bootstraps and the
// others join. Afterwards all three are Ready etcd voters, and one holds the VIP.
func (c *haCluster) bringUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	start := time.Now()
	out, err := labtest.ChalkctlAtContext(ctx, t, nil, c.file, "config", "apply", "--cluster", clusterName)
	if err != nil {
		t.Fatalf("config apply --cluster %s: %v\n%s", clusterName, err, out)
	}
	t.Logf("bring-up took %v", time.Since(start).Round(time.Second))
	for _, name := range haNodes {
		if !strings.Contains(out, "bootstrap "+clusterName+" on "+name) && !strings.Contains(out, "join "+name+": joined") {
			t.Errorf("config apply neither bootstrapped nor joined %s:\n%s", name, out)
		}
	}
	c.makeClients(t)
	labtest.WaitFor(t, 5*time.Minute, "every control plane Ready", func() error { return nodesReady(ctx, c.clients["cp1"], haNodes...) })
	c.checkHealthy(t)
}

// makeClients makes a cluster-admin client of each node's API server at its forwarded port. The
// operation kubeconfig writes the kubeconfig, which contains the VIP.
func (c *haCluster) makeClients(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "kubeconfig", "--cluster", clusterName, "--user", "e2e", "--validity", "1h", "--kubeconfig", path)
	if err != nil {
		t.Fatalf("k8s kubeconfig: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range haNodes {
		cfg, err := clientcmd.RESTConfigFromKubeConfig(data)
		if err != nil {
			t.Fatalf("the kubeconfig: %v\n%s", err, data)
		}
		if want := "https://" + haVIP + ":6443"; cfg.Host != want {
			t.Fatalf("the kubeconfig's server is %s, want %s", cfg.Host, want)
		}
		cfg.Host = fmt.Sprintf("https://127.0.0.1:%d", c.apiPorts[name])
		cfg.ServerName = "kubernetes"
		cfg.Timeout = 30 * time.Second
		if c.clients[name], err = kubernetes.NewForConfig(cfg); err != nil {
			t.Fatal(err)
		}
	}
}

// holders returns the nodes whose status says that they hold the VIP. It skips nodes that do not
// answer.
func (c *haCluster) holders(t *testing.T) []string {
	t.Helper()
	var holders []string
	for _, name := range haNodes {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "status", name)
		if err == nil && strings.Contains(out, "vip: holder") {
			holders = append(holders, name)
		}
	}
	return holders
}

// holder waits until exactly one node holds the VIP and returns it.
func (c *haCluster) holder(t *testing.T) string {
	t.Helper()
	var holders []string
	labtest.WaitFor(t, 3*time.Minute, "one node holding the VIP", func() error {
		if holders = c.holders(t); len(holders) != 1 {
			return fmt.Errorf("VIP holders %v", holders)
		}
		return nil
	})
	return holders[0]
}

// checkHealthy waits until etcd lists the three members and each node's status shows a Ready etcd
// voter, no failed unit and no peer reached from another source address.
func (c *haCluster) checkHealthy(t *testing.T) {
	t.Helper()
	for _, name := range haNodes {
		labtest.WaitFor(t, 3*time.Minute, "the Kubernetes status of "+name, func() error {
			out, err := labtest.ChalkctlAt(t, nil, c.file, "status", name)
			if err != nil {
				return fmt.Errorf("%w\n%s", err, out)
			}
			for _, line := range []string{"kubernetes: control plane, ", "node ready: True", "etcd: voter, "} {
				if !strings.Contains(out, line) {
					return fmt.Errorf("no %q in\n%s", line, out)
				}
			}
			if strings.Contains(out, "failed unit") || strings.Contains(out, "not running") || strings.Contains(out, "source address:") {
				return errors.New(out)
			}
			return nil
		})
	}
	out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "etcd-members", "--cluster", clusterName)
	if err != nil || !strings.Contains(out, "members: 3") {
		t.Errorf("etcd-members: %v\n%s", err, out)
	}
	t.Logf("%s holds the VIP", c.holder(t))
}

// rollingReboot reboots each control plane with chalkctl node reboot. With three etcd voters this
// must not need --allow-disruption. The VIP's holder reboots first, then the new holder if it has
// not rebooted yet, then the rest. While the holder reboots, another node takes over the VIP and
// keeps it when the old holder is back.
func (c *haCluster) rollingReboot(t *testing.T) {
	ctx := t.Context()
	var rebooted []string
	for len(rebooted) < len(haNodes) {
		holder := c.holder(t)
		target := holder
		if slices.Contains(rebooted, holder) {
			for _, name := range haNodes {
				if !slices.Contains(rebooted, name) {
					target = name
					break
				}
			}
		}
		// The probe and the test's client use a node that stays up, preferably the holder.
		other := holder
		if other == target {
			other = haNodes[(slices.Index(haNodes, target)+1)%len(haNodes)]
		}
		cs := c.clients[other]
		probe := c.startProbe(t, cs, other, target)
		start := time.Now()
		out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "reboot", target)
		if err != nil {
			t.Fatalf("node reboot %s: %v\n%s", target, err, out)
		}
		t.Logf("the reboot of %s took %v", target, time.Since(start).Round(time.Second))
		want := []string{"beforeReboot action drain on ", "afterReboot action uncordon on "}
		if target == holder {
			want = append(want, "beforeReboot action vip-release on "+target+`: OK "released the VIPs"`)
		}
		for _, line := range want {
			if !strings.Contains(out, line) {
				t.Errorf("node reboot %s did not print %q:\n%s", target, line, out)
			}
		}
		if strings.Contains(out, "disruptive") {
			t.Errorf("node reboot %s was disruptive with three voters:\n%s", target, out)
		}
		labtest.WaitFor(t, 5*time.Minute, target+" Ready and schedulable", func() error {
			if err := nodesReady(ctx, cs, target); err != nil {
				return err
			}
			n, err := cs.CoreV1().Nodes().Get(ctx, target, metav1.GetOptions{})
			if err != nil {
				return err
			}
			if n.Spec.Unschedulable {
				return errors.New(target + " is cordoned")
			}
			return nil
		})
		c.stopProbe(t, cs, probe, target+" rebooted")
		now := c.holder(t)
		switch {
		case target == holder && now == holder:
			t.Errorf("%s holds the VIP again after its reboot; another node should have taken it over", holder)
		case target != holder && now != holder:
			t.Errorf("the VIP moved from %s to %s while %s rebooted", holder, now, target)
		}
		t.Logf("the VIP was on %s before the reboot of %s and is on %s after it", holder, target, now)
		rebooted = append(rebooted, target)
	}
	c.checkHealthy(t)
	// A run calls vip-resume only if the reboot of the VIP's holder was called off, which no reboot
	// here is. So call both hooks directly, on a node without the VIP, which then does not move.
	standby := haNodes[(slices.Index(haNodes, c.holder(t))+1)%len(haNodes)]
	for _, call := range []struct{ hook, want string }{
		{"vip-release", "it held no VIPs"},
		{"vip-resume", "takes part in the VIP election again"},
	} {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "hook", standby, call.hook)
		if err != nil || !strings.Contains(out, call.want) {
			t.Errorf("%s on %s did not answer %q: %v\n%s", call.hook, standby, call.want, err, out)
		}
	}
}

// removeHolder removes the VIP's holder with chalkctl node remove. The node leaves etcd, and hands
// the VIP to one of the other two control planes before that. It must be the last phase, because
// the cluster then has only two control planes.
func (c *haCluster) removeHolder(t *testing.T) {
	removed := c.holder(t)
	other := haNodes[(slices.Index(haNodes, removed)+1)%len(haNodes)]
	cs := c.clients[other]
	probe := c.startProbe(t, cs, other, removed)
	out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "remove", removed)
	if err != nil {
		t.Fatalf("node remove %s: %v\n%s", removed, err, out)
	}
	want := []string{"drain on ", "etcd-leave on " + removed + ": OK"}
	// The first control plane by name deletes a removed node's Node. If it was removed itself, its
	// Node stays until its machine is taken out of the cluster file.
	if removed != haNodes[0] {
		want = append(want, "revoke on "+haNodes[0]+": OK")
	}
	for _, line := range want {
		if !strings.Contains(out, line) {
			t.Errorf("node remove %s did not print %q:\n%s", removed, line, out)
		}
	}
	now := c.holder(t)
	if now == removed {
		t.Errorf("%s still holds the VIP after it left etcd", removed)
	}
	c.stopProbe(t, cs, probe, removed+" was removed")
	t.Logf("the VIP was on %s before its removal and is on %s after it", removed, now)
	out, err = labtest.ChalkctlAt(t, nil, c.file, "node", "hook", other, "etcd-members")
	if err != nil || !strings.Contains(out, "members: 2") {
		t.Errorf("etcd-members on %s: %v\n%s", other, err, out)
	}
}

// probeScript requests /readyz at the VIP about five times a second. For each request it prints the
// node's uptime, the time of day and ok or fail. The API server allows anonymous requests to its
// health endpoints.
var probeScript = `while true; do
  t="$(cut -d' ' -f1 /proc/uptime) $(date +%T)"
  if timeout 2 wget -q -T 1 --no-check-certificate -O /dev/null https://` + haVIP + `:6443/readyz 2>/dev/null; then
    echo "$t ok"
  else
    echo "$t fail"
  fi
  sleep 0.2
done`

// startProbe runs a pod on node that probes the API server's /readyz at the VIP while target
// reboots or is removed. It waits for the first answer.
func (c *haCluster) startProbe(t *testing.T, cs kubernetes.Interface, node, target string) string {
	t.Helper()
	ctx := t.Context()
	name := "vip-probe-" + target
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PodSpec{
			NodeName:    node,
			Tolerations: []corev1.Toleration{{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}},
			Containers:  []corev1.Container{{Name: "probe", Image: busybox, Command: []string{"sh", "-c", probeScript}}},
		},
	}
	if _, err := cs.CoreV1().Pods("default").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	labtest.WaitFor(t, 5*time.Minute, "the probe on "+node+" reaching the VIP", func() error {
		logs, err := cs.CoreV1().Pods("default").GetLogs(name, &corev1.PodLogOptions{}).DoRaw(ctx)
		if err != nil {
			return err
		}
		if !bytes.Contains(logs, []byte(" ok\n")) {
			return fmt.Errorf("the probe's log:\n%s", logs)
		}
		return nil
	})
	return name
}

// vipGap is how long /readyz at the VIP may fail while a control plane reboots or is removed.
// vip-release hands over the VIPs before the reboot, and etcd-leave before the node leaves etcd,
// which keeps the gap within a second or two. Otherwise the VIPs move only after the holder's API
// server has stopped and the lease has expired, which takes about ten seconds or more.
const vipGap = 5 * time.Second

// stopProbe deletes the probe and logs the longest time /readyz at the VIP did not answer while it
// ran. The VIP must answer again, within vipGap. event says what happened meanwhile, such as "cp1
// rebooted".
func (c *haCluster) stopProbe(t *testing.T, cs kubernetes.Interface, name, event string) {
	t.Helper()
	ctx := t.Context()
	logs, err := cs.CoreV1().Pods("default").GetLogs(name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gap, fails, err := longestGap(logs)
	if err != nil {
		t.Fatalf("the probe's log: %v\n%s", err, logs)
	}
	t.Logf("while %s, /readyz at the VIP failed %d times, at most for %v", event, fails, gap.Round(100*time.Millisecond))
	if gap > vipGap {
		t.Errorf("/readyz at the VIP failed for %v while %s, want at most %v", gap.Round(100*time.Millisecond), event, vipGap)
	}
	if err := cs.CoreV1().Pods("default").Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: new(int64)}); err != nil {
		t.Error(err)
	}
}

// longestGap returns the longest time from an ok line of the probe's log to the next ok line after
// failures, and the number of failed requests. The log must end with an ok line.
func longestGap(logs []byte) (gap time.Duration, fails int, err error) {
	lastOK, inGap := -1.0, false
	var last string
	s := bufio.NewScanner(bytes.NewReader(logs))
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) != 3 {
			return 0, 0, fmt.Errorf("line %q", s.Text())
		}
		result := fields[2]
		sec, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return 0, 0, err
		}
		last = result
		switch result {
		case "ok":
			if inGap && lastOK >= 0 {
				gap = max(gap, time.Duration((sec-lastOK)*float64(time.Second)))
			}
			lastOK, inGap = sec, false
		case "fail":
			fails++
			inGap = true
		default:
			return 0, 0, fmt.Errorf("line %q", s.Text())
		}
	}
	if last != "ok" {
		return 0, 0, errors.New("the VIP does not answer at the log's end")
	}
	return gap, fails, s.Err()
}
