// Command materials writes the materials of a control plane of a new cluster for the VM check node.
// The files are those of the credentials directory that chalkd provides to k8s-prepare, each
// material_<name>.<file>. It generates the secrets file of a cluster lab with the declarations of
// the k8s images and extracts the materials of NODE, a coordinator.
//
//	materials NODE DIR
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/k8ssecrets/k8ssecretstest"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	sdkflavor "github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	sdkmaterials "github.com/chalkos-dev/chalkos/pkg/sdk/materials"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: materials NODE DIR")
		os.Exit(2)
	}
	if err := write(os.Args[1], os.Args[2], time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "materials:", err)
		os.Exit(1)
	}
}

func write(node, dir string, now time.Time) error {
	s, err := clustersecrets.Generate("lab", "k8s", now)
	if err != nil {
		return err
	}
	d := k8ssecretstest.KubernetesDeclarations()
	if _, err := s.Sync(d, now); err != nil {
		return err
	}
	ms, err := sdkmaterials.Cut(s, d, sdkmaterials.Node{Name: node, Role: sdkflavor.Role{Names: []string{"controlplane"}, Coordinator: true}}, now)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "materials")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	state, run := filepath.Join(tmp, "state"), filepath.Join(tmp, "run")
	if err := materials.Write(state, ms); err != nil {
		return err
	}
	var names []string
	for _, m := range ms.GetMaterials() {
		names = append(names, m.GetName())
	}
	if _, err := materials.Grant(run, map[string][]string{"unit": names}, state, nil); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(materials.GrantDir(run, "unit"))
	if err != nil {
		return err
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(materials.GrantDir(run, "unit"), e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "material_"+e.Name()), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
