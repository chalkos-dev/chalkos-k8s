package render

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/schema"
)

// input returns the renderer's input for a homelab node, as chalkd passes it. The documents include
// their schema defaults.
func input(t *testing.T, node string) []byte {
	t.Helper()
	f, err := os.Open("../../../test/fixtures/homelab/" + node + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	docs, err := config.Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := schema.LoadSchemas("../../../test/fixtures/schemas")
	if err != nil {
		t.Fatal(err)
	}
	s, err := config.NewSet(docs, schemas)
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string][]map[string]any{}
	for _, d := range s.Documents() {
		byKind[d.Kind] = append(byKind[d.Kind], d.Object)
	}
	data, err := json.Marshal(map[string]any{"node": map[string]any{"name": node}, "documents": byKind})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func imageFacts(t *testing.T, facts string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flavor-facts.json")
	if err := os.WriteFile(path, []byte(facts), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The homelab's control plane renders its cluster and its settings, and they pass the check.
func TestCluster(t *testing.T) {
	in, err := ReadInput(strings.NewReader(string(input(t, "cp1"))))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := Cluster(in, imageFacts(t, `{"kubernetes": "1.37.3", "cni": "flannel"}`), out); err != nil {
		t.Fatal(err)
	}
	node, err := os.ReadFile(filepath.Join(out, "node.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(node), `"nodeName": "cp1"`) {
		t.Errorf("node.json =\n%s", node)
	}
	if err := CheckCluster(out); err != nil {
		t.Errorf("the check refuses what was rendered: %v", err)
	}
	// Rendering fails on an image without Kubernetes facts and for a node without a name.
	if err := Cluster(in, imageFacts(t, `{}`), t.TempDir()); err == nil {
		t.Error("rendered on an image without a Kubernetes release")
	}
	in.Node = ""
	if err := Cluster(in, imageFacts(t, `{"kubernetes": "1.37.3", "cni": "flannel"}`), t.TempDir()); err == nil || !strings.Contains(err.Error(), "no name") {
		t.Errorf("a node without a name: %v", err)
	}
	// Without a Node and a Cluster document no files are written, and the check passes. Only one of
	// the two is refused.
	empty := t.TempDir()
	if err := Cluster(Input{Node: "n1"}, imageFacts(t, `{}`), empty); err != nil {
		t.Errorf("a node in no cluster: %v", err)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Errorf("a node in no cluster renders %v", entries)
	}
	if err := CheckCluster(empty); err != nil {
		t.Errorf("the check refuses a node in no cluster: %v", err)
	}
	var nodeOnly Input
	nodeOnly.Node = "cp1"
	for _, d := range in.Documents {
		if d.Kind != "Cluster" {
			nodeOnly.Documents = append(nodeOnly.Documents, d)
		}
	}
	if err := Cluster(nodeOnly, imageFacts(t, `{"kubernetes": "1.37.3", "cni": "flannel"}`), t.TempDir()); err == nil || !strings.Contains(err.Error(), "Cluster") {
		t.Errorf("a Node without a Cluster: %v", err)
	}
	// The check refuses a directory with only one of the two files.
	half := t.TempDir()
	if err := os.WriteFile(filepath.Join(half, "node.json"), node, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckCluster(half); err == nil {
		t.Error("the check passes node.json without cluster.json")
	}
}
