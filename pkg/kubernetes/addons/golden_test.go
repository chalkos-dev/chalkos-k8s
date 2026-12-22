package addons

import (
	"path/filepath"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/golden"
)

// TestRenderGolden renders the add-ons of each testdata/<setup>/cluster.json. The clusters differ
// in their families and pod network:
// - dual: dual stack with flannel, and an MTU and ranges other than the defaults
// - ipv4 and ipv6: a single family
// - ipv6-primary-no-flannel: IPv6 primary, without flannel and with another cluster domain
//
// In a diff, review the order of the objects, flanneld's --public-ip arguments and the kube-dns
// family.
func TestRenderGolden(t *testing.T) {
	setups, err := filepath.Glob(filepath.Join("testdata", "*", "cluster.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(setups) != 4 {
		t.Fatalf("setups = %v", setups)
	}
	for _, path := range setups {
		dir := filepath.Dir(path)
		t.Run(filepath.Base(dir), func(t *testing.T) {
			c, err := kubernetes.ReadCluster(path)
			if err != nil {
				t.Fatal(err)
			}
			objects, err := Render(c)
			if err != nil {
				t.Fatal(err)
			}
			golden.Check(t, filepath.Join(dir, "addons.json"), golden.JSON(t, objects))
		})
	}
}
