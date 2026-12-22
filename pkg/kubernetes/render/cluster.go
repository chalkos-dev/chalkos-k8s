// Package render renders the outputs of the k8s flavor from a renderer's input. chalkd passes this
// input, the node's name and its documents by kind, on standard input.
package render

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/translate"
	"github.com/chalkos-dev/chalkos/pkg/config"
)

// Input is a renderer's input: the node's name and its documents of all input kinds.
type Input struct {
	Node      string
	Documents config.Documents
}

// ReadInput reads a renderer's input from r. Numbers keep their exact value, as in config's
// documents.
func ReadInput(r io.Reader) (Input, error) {
	var raw struct {
		Node struct {
			Name string `json:"name"`
		} `json:"node"`
		Documents map[string][]map[string]any `json:"documents"`
	}
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return Input{}, fmt.Errorf("read the renderer's input: %w", err)
	}
	in := Input{Node: raw.Node.Name}
	for _, docs := range raw.Documents {
		for _, d := range docs {
			in.Documents = append(in.Documents, config.FromObject(d))
		}
	}
	config.SortDocuments(in.Documents)
	return in, nil
}

// Cluster writes the output k8s-cluster into out. cluster.json is the cluster that the documents
// describe, on the image whose flavor facts are at imageFacts. node.json has the node's Kubernetes
// settings.
//
// Without a Node and a Cluster document the node is in no cluster, and no files are written.
// Cluster fails if only one of the two exists, if the cluster is invalid, or if the kubelet would
// not start with the settings.
func Cluster(in Input, imageFacts, out string) error {
	_, node := in.Documents.Single(translate.API, "Node")
	_, cluster := in.Documents.Single(translate.API, "Cluster")
	if !node && !cluster {
		return nil
	}
	img, err := kubernetes.ReadImage(imageFacts)
	if err != nil {
		return err
	}
	c, err := translate.Cluster(in.Documents, img)
	if err != nil {
		return fmt.Errorf("the Kubernetes cluster the documents give: %w", err)
	}
	settings, err := translate.Node(in.Documents, in.Node, c)
	if err != nil {
		return err
	}
	for name, v := range map[string]any{filepath.Base(kubernetes.ClusterFile): c, filepath.Base(kubernetes.NodeFile): settings} {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, name), append(data, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// CheckCluster checks the output k8s-cluster in out. The cluster and the node's settings must parse
// and fit together, with the same checks as in the units that read them. An empty output passes,
// because it belongs to a node that is in no cluster.
func CheckCluster(out string) error {
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	c, err := kubernetes.ReadCluster(filepath.Join(out, filepath.Base(kubernetes.ClusterFile)))
	if err != nil {
		return err
	}
	n, err := kubernetes.ReadNode(filepath.Join(out, filepath.Base(kubernetes.NodeFile)))
	if err != nil {
		return err
	}
	_, err = c.NodeIPSelector(n)
	return err
}
