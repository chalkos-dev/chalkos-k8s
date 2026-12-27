package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/manifests"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
)

// etcdManifest is the file name of etcd's static pod.
const etcdManifest = "etcd.json"

// RenderStaticPods writes the static pods from the certificates that Prepare wrote. It refuses if
// etcd's data is missing.
func (s State) RenderStaticPods() error {
	return s.render("")
}

// RenderEtcd writes only etcd's static pod. It is for a node whose etcd joins as a learner, because
// the API server would not start before etcd is a voter.
func (s State) RenderEtcd() error {
	return s.render(etcdManifest)
}

// ForceNewClusterFlag is etcd's flag that makes it drop every other member when it starts.
const ForceNewClusterFlag = "force-new-cluster"

// ErrForcedEtcd means that no static pods are written, because an etcd with --force-new-cluster may
// still run. An API server beside it would let control planes join, and each restart of that etcd
// removes them again.
var ErrForcedEtcd = errors.New("an etcd with --" + ForceNewClusterFlag + " may still run")

// RenderForcedEtcd writes only etcd's static pod, with --force-new-cluster. etcd then starts with the
// node as its only member and keeps its data and IDs. The caller must have removed the static pods.
// From then on nothing writes static pods, until the caller has removed this one, stopped that etcd
// and called ForcedEtcdStopped.
func (s State) RenderForcedEtcd() error {
	if err := s.CheckEtcdData(); err != nil {
		return err
	}
	in, err := s.podInputs()
	if err != nil {
		return err
	}
	in.cluster.ExtraArgs = maps.Clone(in.cluster.ExtraArgs)
	if in.cluster.ExtraArgs == nil {
		in.cluster.ExtraArgs = map[string]map[string]string{}
	}
	etcdArgs := maps.Clone(in.cluster.ExtraArgs["etcd"])
	if etcdArgs == nil {
		etcdArgs = map[string]string{}
	}
	etcdArgs[ForceNewClusterFlag] = "true"
	in.cluster.ExtraArgs["etcd"] = etcdArgs
	pods, err := s.pods(in)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(s.ForcedEtcdMarker(), nil, 0o644); err != nil {
		return err
	}
	return s.writePods(pods, etcdManifest)
}

// ForcedEtcd reports whether an etcd with --force-new-cluster may run.
func (s State) ForcedEtcd() (bool, error) {
	return marked(s.ForcedEtcdMarker())
}

// ForcedEtcdStopped records that no etcd with --force-new-cluster runs and none can start.
func (s State) ForcedEtcdStopped() error {
	return removeIfExists(s.ForcedEtcdMarker())
}

func (s State) checkForcedEtcd() error {
	if forced, err := s.ForcedEtcd(); err != nil || !forced {
		return err
	}
	return ErrForcedEtcd
}

// RemoveStaticPods removes the static pods, so the kubelet stops the control plane.
func (s State) RemoveStaticPods() error {
	return emptyDir(s.Manifests())
}

// RefreshStaticPods renders the static pods again if one is missing or does not use the current
// certificates. The control plane's loop calls it when it starts, and so does a bootstrap of a node
// that is bootstrapped already. If every pod is there and current, it writes nothing, so no pod
// restarts needlessly. Otherwise it writes all of them, and one whose inputs did not change keeps
// its content. While a preparation runs it does nothing, because that renders the pods itself.
func (s State) RefreshStaticPods() error {
	unlock, err := s.lockPKI(false)
	if errors.Is(err, errPKIBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	if prepared, err := s.Prepared(); err != nil || !prepared {
		return err
	}
	if renders, err := s.rendersStaticPods(); err != nil || !renders {
		return err
	}
	in, err := s.podInputs()
	if err != nil {
		return err
	}
	_, err = s.refreshFrom(in)
	return err
}

// refreshFrom writes the static pods from in and the certificates in PKI if a pod is missing or
// stale. wrote reports whether it did. It refuses to write them while etcd's data is missing or an
// etcd with --force-new-cluster may run.
func (s State) refreshFrom(in inputs) (wrote bool, err error) {
	pods, err := s.pods(in)
	if err != nil {
		return false, err
	}
	if stale, err := s.stale(pods); err != nil || !stale {
		return false, err
	}
	if err := s.CheckEtcdData(); err != nil {
		return false, err
	}
	if err := s.checkForcedEtcd(); err != nil {
		return false, err
	}
	return true, s.writePods(pods, "")
}

// StaticPodsStale reports whether a static pod is missing or has a different certificates hash than
// the control plane's current certificates. It is always false on a node that renders no static
// pods.
func (s State) StaticPodsStale() (bool, error) {
	if renders, err := s.rendersStaticPods(); err != nil || !renders {
		return false, err
	}
	in, err := s.podInputs()
	if err != nil {
		return false, err
	}
	pods, err := s.pods(in)
	if err != nil {
		return false, err
	}
	return s.stale(pods)
}

// stale reports whether a static pod in pods is not written, or is written with a different
// certificates hash. A pod is missing after a bootstrap that failed between its marker and the
// rendering.
func (s State) stale(pods map[string][]byte) (bool, error) {
	for name, data := range pods {
		rendered, err := os.ReadFile(filepath.Join(s.Manifests(), name))
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		want, err := certificatesHash(data)
		if err != nil {
			return false, err
		}
		got, err := certificatesHash(rendered)
		if err != nil {
			return false, fmt.Errorf("%s: %w", name, err)
		}
		if got != want {
			return true, nil
		}
	}
	return false, nil
}

// rendersStaticPods reports whether the node runs the control plane's static pods. It does so from
// its bootstrap until it leaves etcd.
func (s State) rendersStaticPods() (bool, error) {
	m, _, err := s.ReadMembership()
	return m == MembershipBootstrapped, err
}

// certificatesHash returns the certificates hash in a static pod's manifest.
func certificatesHash(manifest []byte) (string, error) {
	var pod corev1.Pod
	if err := json.Unmarshal(manifest, &pod); err != nil {
		return "", err
	}
	return pod.Annotations[manifests.CertificatesAnnotation], nil
}

// render writes the static pods from the files that Prepare wrote. If only is not empty, it writes
// just the pod with that file name.
func (s State) render(only string) error {
	if err := s.CheckEtcdData(); err != nil {
		return err
	}
	in, err := s.podInputs()
	if err != nil {
		return err
	}
	return s.renderFrom(in, only)
}

// renderFrom writes the static pods from in and the certificates in PKI. If only is not empty, it
// writes just the pod with that file name. The caller must check etcd's data first. It refuses to
// write them while an etcd with --force-new-cluster may run.
func (s State) renderFrom(in inputs, only string) error {
	if err := s.checkForcedEtcd(); err != nil {
		return err
	}
	pods, err := s.pods(in)
	if err != nil {
		return err
	}
	return s.writePods(pods, only)
}

// writePods writes the static pods. If only is not empty, it writes just the pod with that file
// name.
func (s State) writePods(pods map[string][]byte, only string) error {
	if err := os.MkdirAll(s.Manifests(), 0o755); err != nil {
		return err
	}
	for name, data := range pods {
		if only != "" && name != only {
			continue
		}
		if err := atomicfile.WriteFile(filepath.Join(s.Manifests(), name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// podInputs reads what the static pods are rendered from apart from the certificates: the cluster
// file, and the node's identity with the addresses that Prepare picked.
func (s State) podInputs() (inputs, error) {
	in, err := s.readClusterNode()
	if err != nil {
		return inputs{}, err
	}
	if in.node.IPs, err = s.ReadNodeIPs(); err != nil {
		return inputs{}, fmt.Errorf("the node's addresses: %w", err)
	}
	return in, nil
}

// pods renders the static pods, by file name, from in, the control plane's certificates in PKI and
// the initial cluster.
func (s State) pods(in inputs) (map[string][]byte, error) {
	files, err := readDir(s.PKI)
	if err != nil {
		return nil, fmt.Errorf("read the control plane's certificates: %w", err)
	}
	initialCluster, err := s.ReadInitialCluster()
	if err != nil {
		return nil, err
	}
	return manifests.StaticPods(in.cluster, in.node, s.PKI, files, initialCluster)
}

func readDir(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	return files, err
}

// StaticPods returns the written static pods by component. Before they are written there are none. A
// manifest without a component is an error.
func (s State) StaticPods() (map[string]*corev1.Pod, error) {
	entries, err := os.ReadDir(s.Manifests())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pods := map[string]*corev1.Pod{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.Manifests(), e.Name()))
		if err != nil {
			return nil, err
		}
		var pod corev1.Pod
		if err := json.Unmarshal(data, &pod); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		component := pod.Labels[manifests.LabelComponent]
		if component == "" {
			return nil, fmt.Errorf("%s names no component", e.Name())
		}
		pods[component] = &pod
	}
	return pods, nil
}
