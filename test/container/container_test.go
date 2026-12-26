// Package container tests a Kubernetes cluster of the container platform's image in Docker. A
// control plane and a worker run as privileged containers on their own Docker network, at the
// addresses of the lab's VMs. They pull every image from a registry container on that network.
// chalkctl node state writes their state, chalkctl config apply brings the cluster up, and a pod
// runs on the worker. Another config apply then changes an Addon document of the running cluster.
//
// The flake's app container-test runs it with these variables, without which the test is skipped:
//   - CHALKOS_K8S_CONTAINER_IMAGE: the output of the container image.
//   - CHALKOS_K8S_REGISTRY_IMAGE: the registry's image stream.
//   - The variables of the end-to-end tests.
package container

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

const (
	// The test's network. It is the same as that of the lab's VMs, because
	// test/fixtures/lab/cluster contains their addresses.
	subnet4, subnet6 = "192.168.100.0/24", "fd00:100::/64"
	// registryIP is the address the nodes pull from, as in test/fixtures/container/registries.yaml.
	registryIP = "192.168.100.100"
	// busybox is the workload's image. The registry serves it through the Mirror of docker.io.
	busybox = "docker.io/library/busybox:1.37.0@sha256:66a6306db78bf2dbf3487f293aa8d6990d8e506fdffab9cc43fe422becf886e4"
)

// nodes are the cluster's nodes with their addresses on the test's network.
var nodes = []struct{ name, ipv4, ipv6 string }{
	{"cp1", "192.168.100.11", "fd00:100::11"},
	{"w1", "192.168.100.12", "fd00:100::12"},
}

func TestKubernetesContainers(t *testing.T) {
	image := os.Getenv("CHALKOS_K8S_CONTAINER_IMAGE")
	if image == "" {
		t.Skip("CHALKOS_K8S_CONTAINER_IMAGE names no image of the container platform; nix run .#container-test runs this test")
	}
	labtest.RequireEnv(t, "CHALKOS_K8S_REGISTRY_IMAGE", "CHALKLAB_K8S_IMAGES", "CHALKLAB_CHALKCTL", "CHALKLAB_SECRETS", "CHALKLAB_FIXTURES")
	// Keep chalkctl's runs and contexts apart from the user's.
	t.Setenv("CHALKOSRUNSDIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CHALKOSCONTEXT", "")
	before := hostState(t)
	t.Cleanup(func() {
		if after := hostState(t); !maps.Equal(before, after) {
			t.Errorf("the containers changed their host: %v, then %v", before, after)
		}
	})

	file := fixtures(t, image)
	chalkctl := func(ctx context.Context, args ...string) (string, error) {
		return labtest.ChalkctlContext(ctx, t, append(args, "--file", file)...)
	}
	prefix := "kct-" + randomHex(t)
	network := prefix
	docker(t, "network", "create", "--ipv6", "--subnet", subnet4, "--subnet", subnet6, network)
	t.Cleanup(func() { quiet("network", "rm", network) })

	startRegistry(t, prefix, network)

	tag := load(t, filepath.Join(image, "stream"))
	states := t.TempDir()
	for _, n := range nodes {
		state := filepath.Join(states, n.name)
		out, err := chalkctl(t.Context(), "node", "state", n.name, "--out", state)
		if err != nil || !strings.Contains(out, n.name+": wrote an installed state for image k8s-container (container, root hash ") {
			t.Fatalf("node state %s: %v", n.name, err)
		}
		start(t, prefix, network, tag, n.name, n.ipv4, n.ipv6, state)
	}
	for _, n := range nodes {
		labtest.WaitFor(t, 3*time.Minute, n.name+" answering as an installed node", func() error {
			_, err := chalkctl(t.Context(), "status", n.name)
			return err
		})
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	begin := time.Now()
	out, err := chalkctl(ctx, "config", "apply", "--cluster", "lab")
	if err != nil {
		t.Fatalf("config apply --cluster lab: %v", err)
	}
	t.Logf("bring-up took %v", time.Since(begin).Round(time.Second))
	for _, want := range []string{"bootstrap lab on cp1", "store     lab initialized, cluster ID ", "join w1: joined"} {
		if !strings.Contains(out, want) {
			t.Errorf("config apply did not print %q", want)
		}
	}

	cs := adminClient(t, chalkctl)
	labtest.WaitFor(t, 5*time.Minute, "cp1 and w1 Ready", func() error { return nodesReady(ctx, cs, "cp1", "w1") })
	runPod(t, cs)
	changeAddon(t, cs, chalkctl, file)
	for _, n := range nodes {
		out, err := chalkctl(t.Context(), "status", n.name)
		if err != nil || strings.Contains(out, "failed unit") || !strings.Contains(out, "platform container") {
			t.Errorf("status of %s: %v", n.name, err)
		}
	}
}

// fixtures copies CHALKLAB_FIXTURES and links the image where the container cluster's files expect
// it. It also writes a copy of the test secrets there, with the materials of the image. It returns
// the cluster file.
func fixtures(t *testing.T, image string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fixtures")
	if err := os.CopyFS(dir, os.DirFS(os.Getenv("CHALKLAB_FIXTURES"))); err != nil {
		t.Fatal(err)
	}
	cluster := filepath.Join(dir, "container")
	if err := os.MkdirAll(filepath.Join(cluster, "images"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(image, "image"), filepath.Join(cluster, "images", "k8s-container")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(os.Getenv("CHALKLAB_SECRETS"))
	if err != nil {
		t.Fatal(err)
	}
	secrets := filepath.Join(cluster, "secrets.json")
	if err := os.WriteFile(secrets, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHALKLAB_SECRETS", secrets)
	file := filepath.Join(cluster, "cluster.yaml")
	if out, err := labtest.Chalkctl(t, "secrets", "sync", "--cluster", "lab", "--file", file, "--secrets", secrets); err != nil {
		t.Fatalf("secrets sync: %v\n%s", err, out)
	}
	return file
}

// startRegistry runs the registry at registryIP on the network. From the host, which reaches the
// network over its bridge, it pushes the images listed in CHALKLAB_K8S_IMAGES. Each gets its
// repository without the registry's host, as containerd asks a mirror for it, and the digest of the
// upstream manifest, which pinned references contain.
func startRegistry(t *testing.T, prefix, network string) {
	t.Helper()
	tag := load(t, os.Getenv("CHALKOS_K8S_REGISTRY_IMAGE"))
	container := prefix + "-registry"
	docker(t, "run", "-d", "--name", container, "--network", network, "--ip", registryIP, tag)
	t.Cleanup(func() { quiet("rm", "-f", container) })
	host := registryIP + ":5000"
	labtest.WaitFor(t, time.Minute, "the registry answering", func() error {
		resp, err := http.Get("http://" + host + "/v2/")
		if err != nil {
			return err
		}
		return resp.Body.Close()
	})
	data, err := os.ReadFile(os.Getenv("CHALKLAB_K8S_IMAGES"))
	if err != nil {
		t.Fatal(err)
	}
	var images map[string]string
	if err := json.Unmarshal(data, &images); err != nil {
		t.Fatal(err)
	}
	for ref, dir := range images {
		tagged, digest, _ := strings.Cut(ref, "@")
		tag, err := name.NewTag(tagged)
		if err != nil {
			t.Fatal(err)
		}
		pushLayout(t, dir, host+"/"+tag.RepositoryStr()+":"+tag.TagStr(), digest)
	}
}

// pushLayout pushes the only image of the OCI layout dir to ref with the original bytes of its
// manifest. If digest is not empty, the test fails unless the image has that digest.
func pushLayout(t *testing.T, dir, ref, digest string) {
	t.Helper()
	index, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	if len(manifest.Manifests) != 1 {
		t.Fatalf("%s holds %d images, want one", dir, len(manifest.Manifests))
	}
	img, err := index.Image(manifest.Manifests[0].Digest)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	dst, err := name.NewTag(ref, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(dst, img); err != nil {
		t.Fatalf("push %s: %v", ref, err)
	}
	if got, err := img.Digest(); err != nil || digest != "" && got.String() != digest {
		t.Fatalf("%s pushed as %s, %v, but its pinned reference names %s", dir, got, err, digest)
	}
}

// start runs a node from its state at its addresses on the network. The container is privileged, as
// the kubelet and containerd need. Its options are those of docs/guides/containers.md, except that
// /var is a tmpfs: systemd makes /var/empty immutable in a privileged container, so a volume could
// not be removed. If the test fails, start logs the container's last boot messages.
func start(t *testing.T, prefix, network, tag, node, ipv4, ipv6, state string) {
	t.Helper()
	container := prefix + "-" + node
	stateVolume := container + "-state"
	docker(t, "volume", "create", stateVolume)
	t.Cleanup(func() { quiet("volume", "rm", "-f", stateVolume) })
	// docker cp writes the state into the volume as root, the owner of STATE in the container. It
	// goes through a separate container, because the node's own has a read-only root.
	copier := container + "-copy"
	docker(t, "create", "--name", copier, "-v", stateVolume+":/state", tag)
	t.Cleanup(func() { quiet("rm", "-f", copier) })
	docker(t, "cp", state+"/.", copier+":/state")
	docker(t, "rm", copier)
	docker(t, "create", "--name", container, "--hostname", node, "--privileged", "--cgroupns=private", "--tty", "--read-only",
		"--tmpfs", "/run:nosuid,nodev,noexec", "--tmpfs", "/tmp:nosuid,nodev,noexec", "--tmpfs", "/var:nosuid,nodev,noexec",
		"-v", stateVolume+":/state", "--network", network, "--ip", ipv4, "--ip6", ipv6, tag)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "200", container).CombinedOutput()
			t.Logf("docker logs %s:\n%s", container, out)
		}
		quiet("rm", "-f", container)
	})
	docker(t, "start", container)
}

// adminClient returns a cluster-admin client of the API server. Its kubeconfig comes from chalkctl
// k8s kubeconfig and contains cp1's address on the test's network.
func adminClient(t *testing.T, chalkctl func(context.Context, ...string) (string, error)) kubernetes.Interface {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if out, err := chalkctl(t.Context(), "k8s", "kubeconfig", "--cluster", "lab", "--user", "e2e", "--validity", "1h", "--kubeconfig", path); err != nil {
		t.Fatalf("k8s kubeconfig: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Timeout = 30 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func nodesReady(ctx context.Context, cs kubernetes.Interface, names ...string) error {
	for _, name := range names {
		n, err := cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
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

// runPod runs a pod on w1 that resolves the API server's service through the cluster DNS, and waits
// until the pod has succeeded.
func runPod(t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	pods := cs.CoreV1().Pods("default")
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "client"},
		Spec: corev1.PodSpec{
			NodeSelector:  map[string]string{"kubernetes.io/hostname": "w1"},
			RestartPolicy: corev1.RestartPolicyOnFailure,
			Containers: []corev1.Container{{Name: "client", Image: busybox,
				Command: []string{"nslookup", "kubernetes.default.svc.cluster.local"}}},
		},
	}
	if _, err := pods.Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	labtest.WaitFor(t, 5*time.Minute, "the pod on w1 succeeding", func() error {
		p, err := pods.Get(t.Context(), "client", metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p.Status.Phase != corev1.PodSucceeded {
			return fmt.Errorf("the pod is %s: %v", p.Status.Phase, p.Status.ContainerStatuses)
		}
		return nil
	})
}

// changeAddon delivers a changed Addon document to cp1, whose bring-up applied the object of
// test/fixtures/lab/cluster/addon.yaml. The delivery only reloads the agent. systemd then has to
// replace the unit's credentials inside the container, and the agent has to read the changed
// document in the running process and apply its object.
func changeAddon(t *testing.T, cs kubernetes.Interface, chalkctl func(context.Context, ...string) (string, error), file string) {
	t.Helper()
	applied := func(delivery string) error {
		configMap, err := cs.CoreV1().ConfigMaps("default").Get(t.Context(), "addon", metav1.GetOptions{})
		if err != nil {
			return err
		}
		if got := configMap.Data["delivery"]; got != delivery {
			return fmt.Errorf("the ConfigMap addon is from the %s delivery, want the %s", got, delivery)
		}
		return nil
	}
	// If systemd cannot replace the credentials, config apply can still succeed, and only the unit's
	// journal has the reason. t.Context() has ended by the time of the cleanup.
	t.Cleanup(func() {
		if t.Failed() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_, _ = chalkctl(ctx, "logs", "cp1", "--unit", "k8s-agent.service")
		}
	})
	labtest.WaitFor(t, time.Minute, "the Addon document's object after the bring-up", func() error { return applied("first") })
	starts := agentStarts(t, chalkctl)
	path := filepath.Join(filepath.Dir(file), "..", "lab", "cluster", "addon.yaml")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(document), "delivery: first", "delivery: second", 1)
	if changed == string(document) {
		t.Fatalf("%s has no delivery: first to change", path)
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only a control plane applies the object. A delivery to w1 too would take another minute, in
	// which chalkctl watches the cluster's health.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	if _, err := chalkctl(ctx, "config", "apply", "cp1"); err != nil {
		t.Fatalf("config apply of the changed Addon document: %v", err)
	}
	labtest.WaitFor(t, 2*time.Minute, "the changed Addon document's object", func() error { return applied("second") })
	// A restarted agent reads the changed document in any case. The object would then say nothing
	// about the reload.
	if got := agentStarts(t, chalkctl); got != starts {
		t.Errorf("cp1 had started the agent %d times before the changed Addon document and %d times after it, want no restart", starts, got)
	}
}

// agentStarts returns how often systemd has started k8s-agent.service on cp1 since the container
// started. The journal has every restart. The output of config apply lacks those that chalkd makes
// for changed materials and those after a crash.
func agentStarts(t *testing.T, chalkctl func(context.Context, ...string) (string, error)) int {
	t.Helper()
	out, err := chalkctl(t.Context(), "logs", "cp1", "--unit", "k8s-agent.service")
	if err != nil {
		t.Fatalf("logs of k8s-agent.service on cp1: %v", err)
	}
	starts := strings.Count(out, "systemd[1]: Started ")
	if starts == 0 {
		t.Fatal("the journal of cp1 has no start of k8s-agent.service")
	}
	return starts
}

// load pipes the output of the program stream into docker load and returns the image's name and
// tag. The image is removed when the test ends.
func load(t *testing.T, stream string) string {
	t.Helper()
	cmd := exec.Command(stream)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	load := exec.Command("docker", "load")
	load.Stdin = pipe
	out, err := load.CombinedOutput()
	// If docker load did not read the stream, closing the pipe unblocks the program that writes it.
	pipe.Close()
	if werr := cmd.Wait(); err != nil || werr != nil {
		t.Fatalf("docker load: %v, %v: %s", err, werr, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	tag, ok := strings.CutPrefix(lines[len(lines)-1], "Loaded image: ")
	if !ok {
		t.Fatalf("docker load printed %q", out)
	}
	t.Cleanup(func() { quiet("rmi", tag) })
	return tag
}

// hostState returns what a privileged container could change in its host's kernel: the core pattern
// and the state of each hardware watchdog.
func hostState(t *testing.T) map[string]string {
	t.Helper()
	watchdogs, _ := filepath.Glob("/sys/class/watchdog/watchdog*/state")
	state := map[string]string{}
	for _, path := range append([]string{"/proc/sys/kernel/core_pattern"}, watchdogs...) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		state[path] = strings.TrimSpace(string(data))
	}
	return state
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// quiet runs docker for a cleanup and ignores a failure, which only leaves something behind.
func quiet(args ...string) { _ = exec.Command("docker", args...).Run() }

func randomHex(t *testing.T) string {
	t.Helper()
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}
