package addons

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// kube-proxy's kubeconfig uses the cluster's endpoint exactly as in its URL: the Endpoint's host if
// it has one, or else its address.
func TestKubeProxyServerIsTheEndpoint(t *testing.T) {
	for _, server := range []string{"https://10.0.0.11:6443", "https://k8s.example.com:6443"} {
		c, err := kubernetes.ReadCluster("testdata/ipv4/cluster.json")
		if err != nil {
			t.Fatal(err)
		}
		c.Endpoint = server
		objects, err := Render(c)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(objects)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `\"server\":\"`+server+`\"`) {
			t.Errorf("no kubeconfig names the server %s", server)
		}
	}
}
