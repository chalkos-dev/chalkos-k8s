package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// The variables with the images of TestKubernetesWithoutKubeProxy. Both images have the name of the
// lab's image and are built with chalkos.k8s.kubeProxy.enable = false:
//   - withoutKubeProxyImage differs from the lab's image in nothing else.
//   - nextMinorImage also claims a kubelet of the next Kubernetes minor. It is never booted.
const (
	withoutKubeProxyImage = "CHALKOS_K8S_WITHOUT_KUBE_PROXY_IMAGE_DIR"
	nextMinorImage        = "CHALKOS_K8S_NEXT_MINOR_IMAGE_DIR"
)

// The refusals of a config that does not fit the node's image, as the networking page quotes them.
const (
	proxyMissing    = `chalkctl: the config of cp1: Cluster "default": - at '/spec/images': missing property 'proxy'`
	proxyNotAllowed = `chalkctl: the config of cp1: Cluster "default": - at '/spec/images': additional properties 'proxy' not allowed`
)

// kubeProxyObjects are the objects of kube-proxy, as kubectl get -o name prints them.
const kubeProxyObjects = `daemonset.apps/kube-proxy
configmap/kube-proxy
serviceaccount/kube-proxy
clusterrolebinding.rbac.authorization.k8s.io/chalkos:node-proxier
`

// apiServerRule sends the traffic of the Service kubernetes to cp1's API server. Its only endpoint
// never changes in this test, so the rule shows that a node still has kube-proxy's rules.
const apiServerRule = "dnat to 192.168.100.11:6443"

var (
	// proxyLine is the line of images.proxy in the Cluster document, with the image.
	proxyLine = regexp.MustCompile(`(?m)^ +proxy: (\S+)\n`)
	// apiServerVersion is the version of images.apiServer in the Cluster document.
	apiServerVersion = regexp.MustCompile(`/kube-apiserver:v1\.(\d+)\.\d+@`)
	// nftTable matches a table of nft list ruleset, with its family and name and its content.
	nftTable = regexp.MustCompile(`(?ms)^table (\S+ \S+) \{\n(.*?)^\}`)
	// runningVersions matches the config and the image that chalkctl status says a node runs.
	runningVersions = regexp.MustCompile(`(?m)^(?:config|image) [0-9a-f]+`)
	// addonsApplied matches the facts of a control plane whose agent has applied the add-ons since it
	// started.
	addonsApplied = regexp.MustCompile(`"addonsApplied": ?true`)
	// debugPodName matches the name of the pod that kubectl debug prints.
	debugPodName = regexp.MustCompile(`\bnode-debugger-w1-[a-z0-9]+\b`)
)

// kubeProxySwitch is the lab of TestKubernetesWithoutKubeProxy.
type kubeProxySwitch struct {
	*kubernetesCluster
	// kubeconfig is the file kubectl reads.
	kubeconfig string
	// clusterFile has the Cluster document, and imageLink is the link to the lab's image. The lab's
	// cluster file names both, so every chalkctl command reads them again.
	clusterFile, imageLink string
	// withProxy and withoutProxy are the Cluster document with images.proxy, as in the fixtures, and
	// without it. proxyImage is the image that images.proxy names.
	withProxy, withoutProxy, proxyImage string
}

// TestKubernetesWithoutKubeProxy switches a running cluster of cp1 and w1 to images without
// kube-proxy, as the section "A cluster can run without kube-proxy" of
// docs/how-it-works/networking.md describes. It runs that section's commands, with the real
// kubectl, and checks what the section says about each step. The phases run in order, and a failed
// phase stops the test.
//
// The images keep flannel, because the lab has no CNI that routes Services itself. The page asks
// for such a CNI: flannel loses the API server on a node without kube-proxy's rules. So nothing
// here depends on the pod network after kube-proxy is deleted, and the test does not show that
// Services work without kube-proxy.
//
// The test runs each night and not with a pull request's e2e label, because its four reboots take
// long.
func TestKubernetesWithoutKubeProxy(t *testing.T) {
	labtest.RequireEnv(t, withoutKubeProxyImage, nextMinorImage)
	s := startKubeProxySwitch(t)
	for _, phase := range []struct {
		name string
		run  func(*testing.T)
	}{{"bring-up", s.bringUp}, {"refused", s.refused}, {"upgrade", s.upgradeNodes}, {"delete", s.deleteKubeProxy},
		{"reboot", s.rebootClears}, {"cleanup", s.cleanupClears}, {"rollback", s.rollbackApplies}} {
		if !t.Run(phase.name, phase.run) {
			return
		}
	}
}

// startKubeProxySwitch boots the lab with startCluster and reads the Cluster document. When the
// test ends, it restores the document and the link to the image, which other tests use too.
func startKubeProxySwitch(t *testing.T) *kubeProxySwitch {
	t.Helper()
	s := &kubeProxySwitch{
		kubeconfig:  filepath.Join(t.TempDir(), "kubeconfig"),
		clusterFile: filepath.Join(fixtures, "cluster", "k8s.yaml"),
		imageLink:   filepath.Join(fixtures, "images", "k8s-kvm"),
	}
	document, err := os.ReadFile(s.clusterFile)
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.Readlink(s.imageLink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.writeCluster(t, string(document))
		s.linkImage(t, image)
	})
	proxy := proxyLine.FindStringSubmatch(string(document))
	if proxy == nil {
		t.Fatalf("%s has no images.proxy:\n%s", s.clusterFile, document)
	}
	s.withProxy, s.withoutProxy, s.proxyImage = string(document), strings.Replace(string(document), proxy[0], "", 1), proxy[1]
	s.kubernetesCluster = startCluster(t)
	return s
}

// bringUp brings the cluster up, with kube-proxy, and writes kubectl's kubeconfig.
func (s *kubeProxySwitch) bringUp(t *testing.T) {
	s.kubernetesCluster.bringUp(t)
	s.adminClient(t, s.kubeconfig)
	s.waitForKubeProxy(t)
}

// refused tries the two ways to switch that the page rules out. In both, cp1 would get a config
// without images.proxy on its old image, which requires the field. chalkctl must refuse the config
// and leave both nodes as they are.
func (s *kubeProxySwitch) refused(t *testing.T) {
	before := s.versions(t)

	s.writeCluster(t, s.withoutProxy)
	out, err := labtest.ChalkctlAt(t, nil, s.file, "config", "apply", "--cluster", clusterName, "--allow-disruption")
	if err == nil || !strings.Contains(out, proxyMissing) {
		t.Errorf("config apply without images.proxy: %v, want the refusal %q:\n%s", err, proxyMissing, out)
	}

	// The new kubelet is newer than the running API server, so the control planes come first, with
	// the new config on their old image. The run stops before any node gets an image. So the next
	// minor's image needs no signature of the lab, and nothing pulls its API server.
	s.writeCluster(t, nextMinor(t, s.withoutProxy))
	s.linkImage(t, os.Getenv(nextMinorImage))
	out, err = s.upgrade(t)
	if err == nil || !strings.Contains(out, proxyMissing) {
		t.Errorf("the switch together with a new minor: %v, want the refusal %q:\n%s", err, proxyMissing, out)
	}

	if after := s.versions(t); !slices.Equal(after, before) {
		t.Errorf("after the refusals the nodes run %q, want %q as before", after, before)
	}
}

// upgradeNodes switches both nodes with one chalkctl upgrade, which gives them the image and the
// config together. kube-proxy keeps running on both. From then on the nodes refuse images.proxy.
func (s *kubeProxySwitch) upgradeNodes(t *testing.T) {
	s.writeCluster(t, s.withoutProxy)
	// The lab's firmware boots only images signed with the lab's keys. Later phases read the copy
	// too, so it is in fixtures, which outlives this one.
	signed := filepath.Join(fixtures, "images", "without-kube-proxy")
	if out, err := labtest.RunChalklab(t, "sign", os.Getenv(withoutKubeProxyImage), "--out", signed); err != nil {
		t.Fatalf("chalklab sign: %v\n%s", err, out)
	}
	s.linkImage(t, signed)
	start := time.Now()
	if out, err := s.upgrade(t); err != nil {
		t.Fatalf("upgrade to the image without kube-proxy: %v\n%s", err, out)
	}
	t.Logf("the switch took %v", time.Since(start).Round(time.Second))
	s.waitForKubeProxy(t)

	s.writeCluster(t, s.withProxy)
	out, err := labtest.ChalkctlAt(t, nil, s.file, "config", "apply", "--cluster", clusterName, "--allow-disruption")
	if err == nil || !strings.Contains(out, proxyNotAllowed) {
		t.Errorf("config apply with images.proxy: %v, want the refusal %q:\n%s", err, proxyNotAllowed, out)
	}
	s.writeCluster(t, s.withoutProxy)
}

// deleteKubeProxy deletes kube-proxy's objects with the page's commands. Its rules outlive its pods
// on both nodes.
func (s *kubeProxySwitch) deleteKubeProxy(t *testing.T) {
	s.kubectl(t, "delete", "-n", "kube-system", "daemonset,configmap,serviceaccount", "kube-proxy")
	s.kubectl(t, "delete", "clusterrolebinding", "chalkos:node-proxier")
	if left := s.objects(t); left != "" {
		t.Errorf("the page's commands left these objects of kube-proxy:\n%s", left)
	}
	labtest.WaitFor(t, 3*time.Minute, "kube-proxy's pods to end", func() error {
		if out := s.kubectl(t, "get", "pods", "-n", "kube-system", "-l", "k8s-app=kube-proxy"); !strings.Contains(out, "No resources found") {
			return errors.New(out)
		}
		return nil
	})
	for _, node := range []string{"cp1", "w1"} {
		tables := s.nftTables(t, node)
		if _, ok := tables["ip6 kube-proxy"]; !ok || !strings.Contains(tables["ip kube-proxy"], apiServerRule) {
			t.Errorf("%s lost kube-proxy's rules with its pods; the page says that they stay", node)
		}
	}
}

// rebootClears reboots cp1, which clears its rules. The agent on the new image applies the add-ons
// again at boot, but not kube-proxy.
func (s *kubeProxySwitch) rebootClears(t *testing.T) {
	if out, err := labtest.ChalkctlAt(t, nil, s.file, "node", "reboot", "cp1", "--allow-disruption"); err != nil {
		t.Fatalf("node reboot cp1: %v\n%s", err, out)
	}
	labtest.WaitFor(t, 5*time.Minute, "cp1's agent to apply the add-ons", func() error {
		out, err := labtest.ChalkctlAt(t, nil, s.file, "node", "hook", "cp1", "facts")
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		if !addonsApplied.MatchString(out) {
			return errors.New(out)
		}
		return nil
	})
	if applied := s.objects(t); applied != "" {
		t.Errorf("cp1's agent applied kube-proxy again:\n%s", applied)
	}
	tables := s.nftTables(t, "cp1")
	if left := kubeProxyTables(tables); len(left) != 0 {
		t.Errorf("after its reboot cp1 has the tables %q", left)
	}
	// Without this, an empty ruleset would pass too.
	if _, ok := tables["inet nixos-fw"]; !ok {
		t.Error("after its reboot cp1 lacks its firewall, the table inet nixos-fw")
	}
}

// cleanupClears clears w1's rules without a reboot, with the page's kubectl debug, and deletes the
// pod that the command leaves behind.
func (s *kubeProxySwitch) cleanupClears(t *testing.T) {
	created := s.kubectl(t, "debug", "node/w1", "-n", "kube-system", "--profile=sysadmin", "--image="+s.proxyImage,
		"--", "/usr/local/bin/kube-proxy", "--cleanup")
	debugPod := debugPodName.FindString(created)
	if debugPod == "" {
		t.Fatalf("kubectl debug did not print the name of its pod:\n%s", created)
	}
	var tables map[string]string
	// kubectl debug does not wait for the pod.
	labtest.WaitFor(t, 3*time.Minute, "the cleanup of w1", func() error {
		tables = s.nftTables(t, "w1")
		if left := kubeProxyTables(tables); len(left) != 0 {
			return fmt.Errorf("w1 has the tables %q", left)
		}
		return nil
	})
	if _, ok := tables["inet nixos-fw"]; !ok {
		t.Error("the cleanup removed w1's firewall, the table inet nixos-fw")
	}
	s.kubectl(t, "delete", "pod", "-n", "kube-system", debugPod)
}

// rollbackApplies rolls cp1 back to the image with kube-proxy, whose agent applies it again.
func (s *kubeProxySwitch) rollbackApplies(t *testing.T) {
	if out, err := labtest.ChalkctlAt(t, nil, s.file, "upgrade", "cp1", "--rollback", "--allow-disruption"); err != nil {
		t.Fatalf("upgrade cp1 --rollback: %v\n%s", err, out)
	}
	s.waitForKubeProxy(t)
}

// upgrade runs chalkctl upgrade for the whole cluster. cp1 is the only etcd voter, so its reboot
// needs --allow-disruption.
func (s *kubeProxySwitch) upgrade(t *testing.T) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	return labtest.ChalkctlAtContext(ctx, t, nil, s.file, "upgrade", "--cluster", clusterName, "--allow-disruption", "--yes")
}

// kubectl runs kubectl as a cluster admin and returns its output. The host reaches cp1's API server
// only at the forwarded port, so the arguments replace the kubeconfig's server.
func (s *kubeProxySwitch) kubectl(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	connection := []string{"--kubeconfig", s.kubeconfig, "--server", s.cfg.Host, "--tls-server-name", s.cfg.ServerName}
	out, err := labtest.RunLogged(t, exec.CommandContext(ctx, "kubectl", append(connection, args...)...))
	if err != nil {
		t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// objects returns those of kubeProxyObjects that exist.
func (s *kubeProxySwitch) objects(t *testing.T) string {
	t.Helper()
	return s.kubectl(t, "get", "-n", "kube-system", "daemonset,configmap,serviceaccount,clusterrolebinding",
		"kube-proxy", "chalkos:node-proxier", "--ignore-not-found", "-o", "name")
}

// waitForKubeProxy waits until kube-proxy is ready on both nodes and checks that all its objects
// exist.
func (s *kubeProxySwitch) waitForKubeProxy(t *testing.T) {
	t.Helper()
	labtest.WaitFor(t, 5*time.Minute, "kube-proxy ready on cp1 and w1", func() error {
		daemonSet, err := s.cs.AppsV1().DaemonSets(metav1.NamespaceSystem).Get(t.Context(), "kube-proxy", metav1.GetOptions{})
		if err != nil {
			return err
		}
		if daemonSet.Status.NumberReady != 2 {
			return fmt.Errorf("%d of 2 pods are ready", daemonSet.Status.NumberReady)
		}
		return nil
	})
	if got := s.objects(t); got != kubeProxyObjects {
		t.Errorf("the objects of kube-proxy are\n%swant\n%s", got, kubeProxyObjects)
	}
}

// nftTables returns the content of the node's nftables tables by family and name, such as
// "ip kube-proxy".
func (s *kubeProxySwitch) nftTables(t *testing.T, node string) map[string]string {
	t.Helper()
	out, err := labtest.ChalkctlAt(t, nil, s.file, "node", "diag", node, "nft-ruleset")
	if err != nil {
		t.Fatalf("node diag %s nft-ruleset: %v\n%s", node, err, out)
	}
	tables := map[string]string{}
	for _, match := range nftTable.FindAllStringSubmatch(out, -1) {
		tables[match[1]] = match[2]
	}
	return tables
}

// kubeProxyTables returns the names of kube-proxy's tables among a node's.
func kubeProxyTables(tables map[string]string) []string {
	var names []string
	for _, name := range []string{"ip kube-proxy", "ip6 kube-proxy"} {
		if _, ok := tables[name]; ok {
			names = append(names, name)
		}
	}
	return names
}

// versions returns the config and the image that cp1 and w1 run.
func (s *kubeProxySwitch) versions(t *testing.T) []string {
	t.Helper()
	var versions []string
	for _, node := range []string{"cp1", "w1"} {
		out, err := labtest.ChalkctlAt(t, nil, s.file, "status", node)
		if err != nil {
			t.Fatalf("status of %s: %v\n%s", node, err, out)
		}
		lines := runningVersions.FindAllString(out, -1)
		if len(lines) != 2 {
			t.Fatalf("the status of %s names %q, want its config and its image:\n%s", node, lines, out)
		}
		for _, line := range lines {
			versions = append(versions, node+" "+line)
		}
	}
	return versions
}

// writeCluster replaces the Cluster document.
func (s *kubeProxySwitch) writeCluster(t *testing.T, document string) {
	t.Helper()
	if err := os.WriteFile(s.clusterFile, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
}

// linkImage points the image that the lab's cluster file names at the directory target.
func (s *kubeProxySwitch) linkImage(t *testing.T, target string) {
	t.Helper()
	if err := os.Remove(s.imageLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, s.imageLink); err != nil {
		t.Fatal(err)
	}
}

// nextMinor returns the Cluster document with the first API server of the next Kubernetes minor.
// The digest stays that of the running one.
func nextMinor(t *testing.T, document string) string {
	t.Helper()
	version := apiServerVersion.FindStringSubmatch(document)
	if version == nil {
		t.Fatalf("the Cluster document names no version of the API server:\n%s", document)
	}
	minor, err := strconv.Atoi(version[1])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(document, version[0], fmt.Sprintf("/kube-apiserver:v1.%d.0@", minor+1), 1)
}
