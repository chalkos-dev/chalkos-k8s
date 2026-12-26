package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// configVersionRE matches the version of the config that a node runs, in chalkctl status.
var configVersionRE = regexp.MustCompile(`(?m)^config ([0-9a-f]{64}) `)

// clusterHashRE matches the hash of the output k8s-cluster that a node serves, in chalkctl status.
var clusterHashRE = regexp.MustCompile(`(?m)^k8s-cluster +([0-9a-f]+) `)

// refusedByRE matches the unit of the renderer that refused a config, in the error of chalkctl
// config apply.
var refusedByRE = regexp.MustCompile(`chalkctl logs cp1 --unit=(chalkos-render-k8s-cluster-\S+\.service)`)

// refuseFlag gives cp1 a Cluster document that turns off etcd's check of client certificates. The
// node refuses the config: chalkctl config apply fails and names the unit whose journal names the
// flag. cp1 keeps its config and its output k8s-cluster, from which it writes the static pods. The
// status shows a new output at once, and a new static pod only once the kubelet has made it.
//
// The flag is in the Cluster document of the fixtures' copy, which has its old content afterwards.
func (c *kubernetesCluster) refuseFlag(t *testing.T) {
	path := filepath.Join(fixtures, "cluster", "k8s.yaml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const field = "\n  ipFamilies:"
	unsafe := strings.Replace(string(original), field, "\n  extraArgs: {etcd: {client-cert-auth: \"false\"}}"+field, 1)
	if unsafe == string(original) {
		t.Fatalf("%s has no line for the flag to go before", path)
	}
	version, clusterHash := c.servedConfig(t)

	defer func() {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Error(err)
		}
	}()
	if err := os.WriteFile(path, []byte(unsafe), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := labtest.ChalkctlAt(t, nil, c.file, "config", "apply", "cp1")
	if err == nil {
		t.Fatalf("cp1 took a config that sets etcd's client-cert-auth:\n%s", out)
	}
	unit := refusedByRE.FindStringSubmatch(out)
	if unit == nil {
		t.Fatalf("config apply failed for another reason than the renderer of the cluster: %v\n%s", err, out)
	}
	nowVersion, nowClusterHash := c.servedConfig(t)
	if nowVersion != version {
		t.Errorf("cp1 runs config %s after the refusal, and ran %s before", nowVersion, version)
	}
	if nowClusterHash != clusterHash {
		t.Errorf("cp1 serves the output k8s-cluster %s after the refusal, and served %s before",
			nowClusterHash, clusterHash)
	}

	const refusal = "extraArgs: etcd --client-cert-auth is set by chalkos and cannot be overridden"
	// The journal may get the unit's last lines a moment after the unit failed.
	labtest.WaitFor(t, time.Minute, "the refusal in the journal of "+unit[1], func() error {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "logs", "cp1", "--unit", unit[1])
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		if !strings.Contains(out, refusal) {
			return fmt.Errorf("no %q in\n%s", refusal, out)
		}
		return nil
	})
}

// servedConfig returns the version of the config that cp1 runs and the hash of the output
// k8s-cluster that it serves.
func (c *kubernetesCluster) servedConfig(t *testing.T) (version, clusterHash string) {
	t.Helper()
	out, err := labtest.ChalkctlAt(t, nil, c.file, "status", "cp1")
	config, output := configVersionRE.FindStringSubmatch(out), clusterHashRE.FindStringSubmatch(out)
	if err != nil || config == nil || output == nil {
		t.Fatalf("the config of cp1 and its output k8s-cluster: %v\n%s", err, out)
	}
	return config[1], output[1]
}
