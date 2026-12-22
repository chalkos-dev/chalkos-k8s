package translate

import (
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos/pkg/golden"
)

// release replaces the homelab's Kubernetes release in the golden file. update-pins changes the
// images in the homelab's documents with each new patch release, and the golden file would
// otherwise be out of date.
const release = "homelab-release"

// The homelab worker's documents and the homelab's image result in the cluster in
// testdata/homelab-w1-cluster.json. The image has the same release as its API server image.
func TestClusterHomelabWorker(t *testing.T) {
	docs := homelabSet(t, "w1").Documents()
	var spec struct {
		Images struct {
			APIServer string `json:"apiServer"`
		} `json:"images"`
	}
	cluster := docs.Of(API, "Cluster")
	if len(cluster) != 1 {
		t.Fatalf("the homelab worker has %d Cluster documents, want 1", len(cluster))
	}
	if err := cluster[0].DecodeSpec(&spec); err != nil {
		t.Fatal(err)
	}
	v, err := kubernetes.Images{KubeAPIServer: spec.Images.APIServer}.APIServerVersion()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Cluster(docs, kubernetes.Image{Version: v.String(), CNI: kubernetes.CNIFlannel})
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != v.String() || c.APIServerVersion != v.Release() {
		t.Fatalf("version %q, API server version %q, want both %s", c.Version, c.APIServerVersion, v)
	}
	c.Version, c.APIServerVersion = release, release
	golden.Check(t, "testdata/homelab-w1-cluster.json", golden.JSON(t, c))
}
