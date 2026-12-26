package e2e

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
)

// w1KubeletPort is the kubelet's port on w1, as arguments of the diagnostic tcp-connect.
var w1KubeletPort = []string{"address=192.168.100.12", "port=10250"}

// leave takes the running w1 out of its cluster and back in. The config of w1-in-no-cluster.yaml
// gives w1 neither a Node nor a Cluster document. It goes on trial, and chalkd confirms a trial
// only on a healthy node. w1 still holds its materials, so the trial also covers a node that holds
// materials but is in no cluster.
//
// Out of its cluster w1 runs no kubelet and accepts no VXLAN. Its firewall drops all VXLAN that it
// forwards; TestForwardedVXLAN shows with packets what that rule does.
//
// The delivery ends with the open trial (--until deliver). A run to the end would then wait until
// every Node of the cluster is Ready, and w1's is not without its kubelet.
func (c *kubernetesCluster) leave(t *testing.T) {
	joined := c.vxlanRules(t, "w1")
	if !slices.ContainsFunc(joined, func(rule string) bool {
		return strings.Contains(rule, "ip daddr 192.168.100.12 udp dport 8472") && strings.Contains(rule, "meta mark set")
	}) {
		t.Fatalf("w1 accepts no VXLAN in its cluster: %q", joined)
	}
	if out, err := c.diagnose(t, "w1", "tcp-connect", w1KubeletPort...); err != nil {
		t.Fatalf("w1's kubelet does not answer in its cluster: %v\n%s", err, out)
	}

	// Unlike the lab's own cluster file, this one does not have the nodes' forwarded ports.
	withoutCluster := func(args ...string) (string, error) {
		for _, name := range []string{"cp1", "w1"} {
			args = append(args, "--address", name+"="+c.Nodes[name].Addr)
		}
		return labtest.ChalkctlAt(t, nil, filepath.Join(fixtures, "w1-in-no-cluster.yaml"), args...)
	}
	if out, err := withoutCluster("config", "apply", "w1", "--try", "5m", "--until", "deliver"); err != nil {
		t.Fatalf("config apply w1 --try: %v\n%s", err, out)
	}
	out, err := withoutCluster("config", "confirm", "w1")
	if err != nil || !strings.Contains(out, "the trial is confirmed") {
		t.Fatalf("config confirm w1: %v\n%s", err, out)
	}

	out, err = labtest.ChalkctlAt(t, nil, c.file, "status", "w1")
	if err != nil || !strings.Contains(out, "kubernetes: no cluster") || strings.Contains(out, "failed unit") {
		t.Errorf("the status of w1 out of its cluster: %v\n%s", err, out)
	}
	if !strings.Contains(out, "materials: cluster "+clusterName) {
		t.Errorf("w1 holds no materials, so its trial says nothing about a node that does:\n%s", out)
	}
	if rules := c.vxlanRules(t, "w1"); !slices.Equal(rules, []string{"udp dport 8472 drop"}) {
		t.Errorf("w1's rules for VXLAN out of its cluster are %q, want only the drop of what it forwards", rules)
	}
	if out, err := c.diagnose(t, "w1", "tcp-connect", w1KubeletPort...); err == nil || !strings.Contains(out, "connection refused") {
		t.Errorf("w1's kubelet still runs out of its cluster: %v\n%s", err, out)
	}

	// The previous config puts w1 back into the cluster, for the phases that follow.
	if out, err := labtest.ChalkctlAt(t, nil, c.file, "config", "rollback", "w1"); err != nil {
		t.Fatalf("config rollback w1: %v\n%s", err, out)
	}
	// The Node may have stayed Ready since w1 left, so ask the kubelet itself first.
	labtest.WaitFor(t, 3*time.Minute, "w1's kubelet back", func() error {
		_, err := c.diagnose(t, "w1", "tcp-connect", w1KubeletPort...)
		return err
	})
	labtest.WaitFor(t, 5*time.Minute, "w1 Ready again", func() error { return nodesReady(t.Context(), c.cs, "w1") })
	if rules := c.vxlanRules(t, "w1"); !slices.Equal(rules, joined) {
		t.Errorf("w1's rules for VXLAN back in its cluster are %q, want %q as before", rules, joined)
	}
	c.status(t)
}

// diagnose runs the node's diagnostic with the arguments and returns its output. It fails if the
// diagnostic does.
func (c *kubernetesCluster) diagnose(t *testing.T, node, diagnostic string, args ...string) (string, error) {
	t.Helper()
	return labtest.ChalkctlAt(t, nil, c.file, append([]string{"node", "diag", node, diagnostic}, args...)...)
}

// vxlanRules returns the rules about flannel's VXLAN port in the node's table k8s-vxlan.
func (c *kubernetesCluster) vxlanRules(t *testing.T, node string) []string {
	t.Helper()
	ruleset, err := c.diagnose(t, node, "nft-ruleset")
	if err != nil {
		t.Fatalf("the ruleset of %s: %v\n%s", node, err, ruleset)
	}
	_, table, found := strings.Cut(ruleset, "table inet k8s-vxlan {\n")
	if !found {
		t.Fatalf("%s has no table k8s-vxlan:\n%s", node, ruleset)
	}
	table, _, _ = strings.Cut(table, "\n}")
	var rules []string
	for line := range strings.Lines(table) {
		if strings.Contains(line, "udp dport 8472") {
			rules = append(rules, strings.TrimSpace(line))
		}
	}
	return rules
}
