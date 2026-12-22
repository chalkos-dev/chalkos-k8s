package addons

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// On the container platform, kube-proxy does not change the host kernel's nf_conntrack_max. It also
// does not mount /lib/modules, which a container node's read-only root lacks. On other platforms it
// does both.
func TestKubeProxyOnTheContainerPlatform(t *testing.T) {
	c, err := kubernetes.ReadCluster("testdata/ipv4/cluster.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, container := range []bool{false, true} {
		c.Container = container
		objects, err := Render(c)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(objects)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Conntrack *struct {
				MaxPerCore *int `json:"maxPerCore"`
			} `json:"conntrack"`
		}
		if err := json.Unmarshal([]byte(kubeProxyConfig(t, data)), &config); err != nil {
			t.Fatal(err)
		}
		conntrack := config.Conntrack != nil && config.Conntrack.MaxPerCore != nil && *config.Conntrack.MaxPerCore == 0
		modules := strings.Contains(string(data), `"/lib/modules"`)
		if conntrack != container || modules == container {
			t.Errorf("container %v: conntrack.maxPerCore 0 %v, /lib/modules mounted %v", container, conntrack, modules)
		}
	}
}

// kubeProxyConfig returns config.conf from the ConfigMap kube-proxy among the rendered objects.
func kubeProxyConfig(t *testing.T, objects []byte) string {
	t.Helper()
	var list []struct {
		Kind     string                `json:"kind"`
		Metadata struct{ Name string } `json:"metadata"`
		Data     map[string]string     `json:"data"`
	}
	if err := json.Unmarshal(objects, &list); err != nil {
		t.Fatal(err)
	}
	for _, o := range list {
		if o.Kind == "ConfigMap" && o.Metadata.Name == "kube-proxy" {
			return o.Data["config.conf"]
		}
	}
	t.Fatal("no ConfigMap kube-proxy")
	return ""
}
