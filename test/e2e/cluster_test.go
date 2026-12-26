package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// clusterLab is the metadata.name of cluster-lab.yaml, which chalklab uses to name the lab's state
// directory.
const clusterLab = "k8s-cluster"

// clusterName is the Cluster of cluster.yaml. Its secrets file is a copy of CHALKLAB_SECRETS,
// secrets.json in the fixtures.
const clusterName = "lab"

// registryGuest is the address where the nodes reach the test's registry. chalklab forwards it to
// the host.
const registryGuest = "10.0.2.100:5000"

// apiServerPort is the API server's port on cp1, which the lab file forwards to the host.
const apiServerPort = 6443

// busybox is the workload's image. The test's registry serves it through the Mirror of docker.io.
const busybox = "docker.io/library/busybox:1.37.0@sha256:66a6306db78bf2dbf3487f293aa8d6990d8e506fdffab9cc43fe422becf886e4"

// kubernetesCluster is the lab of TestKubernetesCluster.
type kubernetesCluster struct {
	*labtest.Lab
	// file is the lab's cluster file, in which cp1 and w1 have their forwarded ports as addresses.
	file string
	// apiPort and registryPort are the host's ports that are forwarded to cp1's API server and
	// cluster registry.
	apiPort, registryPort int
	// cs is a cluster-admin client of the cluster and cfg its config. bringUp sets them.
	cs  kubernetes.Interface
	cfg *rest.Config
}

// TestKubernetesCluster brings up a cluster of cp1 and w1 with startCluster and runs the phases
// below in order. A failed phase stops the test. The reboots are in TestKubernetesReboot, so that
// each test stays within its time limit.
func TestKubernetesCluster(t *testing.T) {
	c := startCluster(t)
	restoreAddon(t)
	for _, phase := range []struct {
		name string
		run  func(*testing.T)
	}{{"bring-up", c.bringUp}, {"pods", c.pods}, {"status", c.status}, {"addon", c.addon},
		{"registry", c.registry}, {"registry-client-certificate", c.registryClientCertificate},
		{"flag-change", c.changeFlag}, {"refused-flag", c.refuseFlag}, {"renewals", c.renewals},
		{"registry-after-renewals", c.registryAfterRenewals},
		{"stopped-rotation", c.stoppedRotation}, {"rotations", c.rotations}, {"leave", c.leave},
		{"remove", c.remove}, {"revoke", c.revoke}, {"remove-unregistered", c.removeUnregistered}} {
		if !t.Run(phase.name, phase.run) {
			return
		}
	}
}

// TestKubernetesReboot brings up a cluster of cp1 and w1 with startCluster and reboots w1, then
// cp1, through the descriptor's phases.
func TestKubernetesReboot(t *testing.T) {
	c := startCluster(t)
	for _, phase := range []struct {
		name string
		run  func(*testing.T)
	}{{"bring-up", c.bringUp}, {"reboot", c.reboot}} {
		if !t.Run(phase.name, phase.run) {
			return
		}
	}
}

// startCluster boots cp1, a control plane of 2048 MiB, and w1, a worker of 1024 MiB, through
// chalklab, which installs them without materials. The nodes pull every container image from a
// registry the test serves. They reach it at 10.0.2.100:5000 on their user-mode NICs, which
// chalklab forwards to the host.
func startCluster(t *testing.T) *kubernetesCluster {
	t.Helper()
	labtest.RequireEnv(t, "CHALKLAB_CHALKLAB", "CHALKLAB_CHALKCTL", "CHALKLAB_SECRETS", "CHALKLAB_FIXTURES", "CHALKOS_K8S_IMAGE_DIR", "CHALKLAB_K8S_IMAGES")
	dir := labtest.VMDir(t)
	labSecrets(t, filepath.Join(fixtures, "cluster.yaml"))
	forward := registryGuest + "=" + startRegistry(t)
	labtest.StartNTP(t)
	l := labtest.StartLab(t, dir, clusterLab, filepath.Join(fixtures, "cluster-lab.yaml"), "--guest-forward", forward)
	c := &kubernetesCluster{Lab: l, file: filepath.Join(l.State, "chalkos.yaml")}
	for _, n := range l.Lab.Nodes {
		for _, f := range n.Forwards {
			switch {
			case n.Name == "cp1" && f.Guest == apiServerPort:
				c.apiPort = f.Host
			case n.Name == "cp1" && f.Guest == clusterRegistryPort:
				c.registryPort = f.Host
			}
		}
	}
	if c.apiPort == 0 || c.registryPort == 0 {
		t.Fatalf("the lab forwards no port to cp1's API server, port %d, or its cluster registry, port %d", apiServerPort, clusterRegistryPort)
	}
	return c
}

// writableSecrets copies the secrets file src to name in the copy of the fixtures and returns the
// copy's path. The Cluster in file has name in spec.secrets.file, where labtest.Setup made a link
// to the read-only file in the store. chalkctl needs a writable file, because it records the
// cluster's ID there.
//
// It also adds the materials that the cluster's images declare. chalkctl install requires them and
// the bring-up delivers them.
func writableSecrets(t *testing.T, file, cluster, src, name string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fixtures, name)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := labtest.Chalkctl(t, "secrets", "sync", "--cluster", cluster, "--file", file, "--secrets", path); err != nil {
		t.Fatalf("secrets sync --cluster %s: %v\n%s", cluster, err, out)
	}
	return path
}

// labSecrets makes a writable copy of CHALKLAB_SECRETS, the secrets file of the cluster lab in
// file, and points CHALKLAB_SECRETS at it. The copy is secrets.json, as in the fixtures' Cluster
// lab. labtest runs chalkctl with it.
func labSecrets(t *testing.T, file string) {
	t.Helper()
	t.Setenv("CHALKLAB_SECRETS", writableSecrets(t, file, clusterName, os.Getenv("CHALKLAB_SECRETS"), labtest.FixtureSecretsFile))
}

// bringUp brings the cluster up with chalkctl config apply. cp1 gets its materials and bootstraps,
// and w1 joins once cp1's Node is Ready. Afterwards both Nodes are Ready and the secrets file has
// the cluster's etcd ID.
func (c *kubernetesCluster) bringUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	start := time.Now()
	out, err := labtest.ChalkctlAtContext(ctx, t, nil, c.file, "config", "apply", "--cluster", clusterName)
	if err != nil {
		t.Fatalf("config apply --cluster %s: %v\n%s", clusterName, err, out)
	}
	t.Logf("bring-up took %v", time.Since(start).Round(time.Second))
	for _, want := range []string{"bootstrap " + clusterName + " on cp1", "store     " + clusterName + " initialized, cluster ID ", "join w1: joined"} {
		if !strings.Contains(out, want) {
			t.Errorf("config apply did not print %q:\n%s", want, out)
		}
	}
	c.cs = c.adminClient(t, filepath.Join(t.TempDir(), "kubeconfig"))
	labtest.WaitFor(t, 5*time.Minute, "cp1 and w1 Ready", func() error { return nodesReady(ctx, c.cs, "cp1", "w1") })
	for _, name := range []string{"cp1", "w1"} {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "status", name)
		if err != nil || strings.Contains(out, "failed unit") {
			t.Errorf("status of %s: %v\n%s", name, err, out)
		}
	}
}

// adminClient returns a cluster-admin client of the API server at its forwarded port. The operation
// kubeconfig writes its kubeconfig to path and overwrites an older one. The kubeconfig contains the
// API server's endpoint, which the host can only reach through the forwarded port.
func (c *kubernetesCluster) adminClient(t *testing.T, path string) kubernetes.Interface {
	t.Helper()
	out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "kubeconfig", "--cluster", clusterName, "--user", "e2e", "--validity", "1h", "--kubeconfig", path, "--overwrite")
	if err != nil {
		t.Fatalf("k8s kubeconfig: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		t.Fatalf("the kubeconfig: %v\n%s", err, data)
	}
	if want := "https://192.168.100.11:6443"; cfg.Host != want {
		t.Errorf("the kubeconfig's server is %s, want %s", cfg.Host, want)
	}
	cfg.Host = fmt.Sprintf("https://127.0.0.1:%d", c.apiPort)
	// The API server's certificate is valid for kubernetes, but not for the host's forwarded
	// address.
	cfg.ServerName = "kubernetes"
	cfg.Timeout = 30 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.cfg = cfg
	return cs
}

// pods runs an HTTP server pod on cp1 and a client pod on w1. The client fetches the server's page
// from the server pod's IPv4 and IPv6 addresses over flannel's VXLAN, and resolves the API server's
// service through the cluster DNS.
func (c *kubernetesCluster) pods(t *testing.T) {
	ctx := t.Context()
	pods := c.cs.CoreV1().Pods("default")
	server := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "server"},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"kubernetes.io/hostname": "cp1"},
			Tolerations:  []corev1.Toleration{{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}},
			Containers: []corev1.Container{{
				Name: "server", Image: busybox,
				Command: []string{"sh", "-c", "echo served > /tmp/index.html && exec httpd -f -p 8080 -h /tmp"},
			}},
		},
	}
	if _, err := pods.Create(ctx, server, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var ips []string
	labtest.WaitFor(t, 5*time.Minute, "the server pod running with an address of each family", func() error {
		p, err := pods.Get(ctx, "server", metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p.Status.Phase != corev1.PodRunning || len(p.Status.PodIPs) != 2 {
			return fmt.Errorf("the server pod is %s with the addresses %v: %v", p.Status.Phase, p.Status.PodIPs, p.Status.ContainerStatuses)
		}
		ips = nil
		for _, ip := range p.Status.PodIPs {
			ips = append(ips, ip.IP)
		}
		return nil
	})
	script := "set -e; nslookup kubernetes.default.svc.cluster.local"
	for _, ip := range ips {
		host := ip
		if strings.Contains(ip, ":") {
			host = "[" + ip + "]"
		}
		script += fmt.Sprintf("; wget -qO- http://%s:8080/ | grep -q served", host)
	}
	client := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "client"},
		Spec: corev1.PodSpec{
			NodeSelector:  map[string]string{"kubernetes.io/hostname": "w1"},
			RestartPolicy: corev1.RestartPolicyOnFailure,
			Containers:    []corev1.Container{{Name: "client", Image: busybox, Command: []string{"sh", "-c", script}}},
		},
	}
	if _, err := pods.Create(ctx, client, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	labtest.WaitFor(t, 5*time.Minute, "the client pod on w1 reaching the server on cp1", func() error {
		p, err := pods.Get(ctx, "client", metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p.Status.Phase != corev1.PodSucceeded {
			return fmt.Errorf("the client pod is %s: %v", p.Status.Phase, p.Status.ContainerStatuses)
		}
		return nil
	})
	t.Logf("the client reached the server after %v", time.Since(start).Round(time.Second))
}

// nodesReady checks that the Nodes names are Ready.
func nodesReady(ctx context.Context, cs kubernetes.Interface, names ...string) error {
	for _, name := range names {
		n, err := cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("node %s is not registered", name)
		}
		if err != nil {
			return err
		}
		ready := false
		for _, c := range n.Status.Conditions {
			ready = ready || c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
		}
		if !ready {
			return errors.New("node " + name + " is not Ready")
		}
	}
	return nil
}

// status checks the Kubernetes section of chalkctl status on both nodes, which comes from the
// status hook. On w1 it also expects the expiry of the kubelet serving CA, the reason why a worker
// holds that CA's certificate. The operation etcd-members lists cp1 as etcd's only voter and its
// leader.
func (c *kubernetesCluster) status(t *testing.T) {
	for name, want := range map[string][]string{
		"cp1": {"kubernetes: control plane, bootstrapped", "node ready: True", "etcd: voter, leader, cluster "},
		"w1":  {"kubernetes: worker, joined", "node ready: True", "material kubeletServingCA  expires "},
	} {
		labtest.WaitFor(t, 3*time.Minute, "the Kubernetes status of "+name, func() error {
			out, err := labtest.ChalkctlAt(t, nil, c.file, "status", name)
			if err != nil {
				return fmt.Errorf("%w\n%s", err, out)
			}
			for _, line := range want {
				if !strings.Contains(out, line) {
					return fmt.Errorf("no %q in\n%s", line, out)
				}
			}
			if strings.Contains(out, "kubernetes unknown") || strings.Contains(out, "not running") {
				return errors.New(out)
			}
			return nil
		})
	}
	out, err := labtest.ChalkctlAt(t, nil, c.file, "k8s", "etcd-members", "--cluster", clusterName)
	// The output has the node the hook ran on and its message, and then the table with cp1's
	// member.
	if err != nil || !strings.Contains(out, "etcd-members on cp1") || !strings.Contains(out, "members: 1") || strings.Count(out, "cp1") < 2 {
		t.Errorf("etcd-members: %v\n%s", err, out)
	}
}

// addon delivers a changed Addon document to the running cluster. The bring-up applied the object
// of cluster/addon.yaml. The delivery only reloads the agent, so the agent of cp1 has to read the
// changed document in the running process and apply its object.
func (c *kubernetesCluster) addon(t *testing.T) {
	labtest.WaitFor(t, time.Minute, "the Addon document's object after the bring-up", func() error { return c.addonApplied(t, "first") })
	starts := c.agentStarts(t)
	changeAddon(t, "first", "second")
	out, err := labtest.ChalkctlAt(t, nil, c.file, "config", "apply", "--cluster", clusterName)
	if err != nil {
		t.Fatalf("config apply of the changed Addon document: %v\n%s", err, out)
	}
	labtest.WaitFor(t, 2*time.Minute, "the changed Addon document's object", func() error { return c.addonApplied(t, "second") })
	// A restarted agent reads the changed document in any case. The object would then say nothing
	// about the reload.
	if got := c.agentStarts(t); got != starts {
		t.Errorf("cp1 had started the agent %d times before the changed Addon document and %d times after it, want no restart", starts, got)
	}
}

// agentStarts returns how often systemd has started k8s-agent.service on cp1 since the boot. The
// journal has every restart. The output of config apply lacks those that chalkd makes for changed
// materials and those after a crash.
func (c *kubernetesCluster) agentStarts(t *testing.T) int {
	t.Helper()
	out, err := labtest.ChalkctlAt(t, nil, c.file, "logs", "cp1", "--unit", "k8s-agent.service")
	if err != nil {
		t.Fatalf("logs of k8s-agent.service on cp1: %v\n%s", err, out)
	}
	starts := strings.Count(out, "systemd[1]: Started ")
	if starts == 0 {
		t.Fatalf("the journal of cp1 has no start of k8s-agent.service:\n%s", out)
	}
	return starts
}

// addonApplied checks that the ConfigMap in the cluster is the one that cluster/addon.yaml held in
// the delivery.
func (c *kubernetesCluster) addonApplied(t *testing.T, delivery string) error {
	configMap, err := c.cs.CoreV1().ConfigMaps("default").Get(t.Context(), "addon", metav1.GetOptions{})
	if err != nil {
		return err
	}
	if got := configMap.Data["delivery"]; got != delivery {
		return fmt.Errorf("the ConfigMap addon is from the %s delivery, want the %s", got, delivery)
	}
	return nil
}

// restoreAddon puts cluster/addon.yaml back once t has ended. The tests of this package share the
// copy of the fixtures, and a repeated run expects the document of the first delivery.
func restoreAddon(t *testing.T) {
	t.Helper()
	path := filepath.Join(fixtures, "cluster", "addon.yaml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Error(err)
		}
	})
}

// changeAddon changes the object in cluster/addon.yaml from that of one delivery to that of the
// next.
func changeAddon(t *testing.T, from, to string) {
	t.Helper()
	path := filepath.Join(fixtures, "cluster", "addon.yaml")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(document), "delivery: "+from, "delivery: "+to, 1)
	if changed == string(document) {
		t.Fatalf("%s has no delivery: %s to change", path, from)
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reboot reboots w1, then cp1, with chalkctl node reboot, which runs the descriptor's phases. A
// node is drained through cp1 before its reboot and uncordoned after it. cp1 is the only etcd
// voter, so etcd and the API are down while it reboots, and it needs --allow-disruption. Both nodes
// come back Ready and schedulable, and the status shows no problem.
func (c *kubernetesCluster) reboot(t *testing.T) {
	ctx := t.Context()
	for _, step := range []struct {
		node string
		args []string
		want []string
	}{
		{"w1", nil, []string{"beforeReboot action drain on cp1: OK", "afterReboot action uncordon on cp1: OK"}},
		{"cp1", []string{"--allow-disruption"}, []string{"disruptive, allowed", "beforeReboot action drain on cp1: OK", "afterReboot action uncordon on cp1: OK"}},
	} {
		start := time.Now()
		args := append([]string{"node", "reboot", step.node}, step.args...)
		out, err := labtest.ChalkctlAt(t, nil, c.file, args...)
		if err != nil {
			t.Fatalf("node reboot %s: %v\n%s", step.node, err, out)
		}
		t.Logf("the reboot of %s took %v", step.node, time.Since(start).Round(time.Second))
		for _, line := range step.want {
			if !strings.Contains(out, line) {
				t.Errorf("node reboot %s did not print %q:\n%s", step.node, line, out)
			}
		}
		labtest.WaitFor(t, 5*time.Minute, step.node+" Ready and schedulable", func() error {
			if err := nodesReady(ctx, c.cs, step.node); err != nil {
				return err
			}
			n, err := c.cs.CoreV1().Nodes().Get(ctx, step.node, metav1.GetOptions{})
			if err != nil {
				return err
			}
			if n.Spec.Unschedulable {
				return errors.New(step.node + " is cordoned")
			}
			return nil
		})
	}
	c.status(t)
}
