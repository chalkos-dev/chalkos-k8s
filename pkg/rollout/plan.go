package rollout

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/imageref"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/translate"
)

// PlanArgs are the arguments of the plan hook: every node of the cluster that the run read, with
// its current and desired config and image and its facts, and the run's flags.
type PlanArgs struct {
	Nodes map[string]PlanNode `json:"nodes"`
	Flags Flags               `json:"flags"`
}

// Flags are the flags of the k8s descriptor, with the values from the run's --set.
type Flags struct {
	AllowDowngrade bool `json:"allowDowngrade"`
	DeleteEmptyDir bool `json:"deleteEmptyDir"`
}

// PlanNode is a node in the plan's arguments. Its status is the answer of the facts hook; the plan
// only reads the part in NodeFacts.
type PlanNode struct {
	Running PlanState      `json:"running"`
	Desired PlanState      `json:"desired"`
	Status  map[string]any `json:"status"`
}

// facts returns the part of the node's facts that the plan reads.
func (p PlanNode) facts() (NodeFacts, error) {
	var f NodeFacts
	data, err := json.Marshal(p.Status)
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	return f, err
}

// PlanState is a node's config and image, either the current or the desired ones.
type PlanState struct {
	Config PlanConfig `json:"config"`
	Image  ImageFacts `json:"image"`
}

// PlanConfig is a node's config in the form a descriptor reads.
type PlanConfig struct {
	Version   string     `json:"version"`
	Documents []Document `json:"documents"`
}

// Document is a document of a node's config.
type Document struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Name       string         `json:"name"`
	Spec       map[string]any `json:"spec"`
}

// ImageFacts are an image's flavor facts, which a descriptor reads as node.image: the kubelet's
// release, the pod network and whether the image is for the container platform. They are empty for
// an image without them.
type ImageFacts struct {
	Kubernetes string `json:"kubernetes,omitempty"`
	CNI        string `json:"cni,omitempty"`
	Container  bool   `json:"container,omitempty"`
}

// NodeFacts is the part of a node's facts, node.status.k8s, that the plan reads: its type and the
// releases it runs.
type NodeFacts struct {
	Kind     string   `json:"kind"`
	Versions Versions `json:"versions"`
}

// Versions are the releases a node runs, such as 1.37.3: the API server of its running config and
// the kubelet of its image.
type Versions struct {
	APIServer string `json:"apiServer"`
	Kubelet   string `json:"kubelet"`
}

// ControlPlane is the kind of a control plane in a node's facts.
const ControlPlane = k8s.KindControlPlane

// PlanFacts is the answer of the plan hook: the stages, in the engine's format.
type PlanFacts struct {
	Stages []PlanStage `json:"stages"`
}

// PlanStage is a stage of the plan. It starts once requires is true and gives the nodes matched by
// select the desired config and the named image. It is skipped if done is already true.
type PlanStage struct {
	Name     string         `json:"name"`
	Select   string         `json:"select"`
	Config   string         `json:"config"`
	Image    string         `json:"image"`
	Requires string         `json:"requires,omitempty"`
	Done     string         `json:"done,omitempty"`
	Versions map[string]any `json:"versions,omitempty"`
}

// atNewAPIServer is true once the running config of every bootstrapped control plane names the
// stage's API server.
const atNewAPIServer = `cluster.nodes.filter(n, n.role.coordinator && n.status.k8s.phase == "bootstrapped").all(n, n.status.k8s.versions.apiServer == stage.versions.apiServer)`

// planNode is what Plan needs to know about a node.
type planNode struct {
	name, kind string
	// api and kubelet are the running versions, zero if unknown.
	api, kubelet imageref.Version
	// wantAPI is the API server of the desired config, and wantsAPI says whether it has one.
	// newKubelet is the kubelet of the desired image if the image changes.
	wantAPI    imageref.Version
	wantsAPI   bool
	newKubelet *imageref.Version
}

// Plan splits a change of the cluster into stages if it changes the API server, including patch
// releases. The control planes go first, one at a time in the descriptor's order. The other nodes
// follow once every control plane runs the new API server.
//
// An upgrade's kubelet may be newer than the API servers the control planes run. The control planes
// then first get only the config, on their current images, and every node gets the image
// afterwards. A change that keeps the API server needs no stages.
//
// Plan compares the desired API server with what the nodes run and applies Kubernetes's version
// skew policy. It denies:
//   - two different versions in the desired configs (VERSIONS_DIFFER),
//   - another major version (MAJOR_DIFFERS),
//   - skipping a minor, up or down (MINOR_SKIPPED),
//   - a downgrade by a minor (DOWNGRADE_UNSUPPORTED), unless allowDowngrade is set and a control
//     plane still runs the older minor. That finishes the rollback of an upgrade that has not
//     reached every control plane,
//   - a kubelet newer than the API server (KUBELET_NEWER) or more than three minors older
//     (KUBELET_TOO_OLD),
//   - a version it cannot read (VERSION_UNKNOWN).
func Plan(a PlanArgs) hook.Result[PlanFacts] {
	var nodes []planNode
	for _, name := range slices.Sorted(maps.Keys(a.Nodes)) {
		n, err := readPlanNode(name, a.Nodes[name])
		if err != nil {
			return hook.Denied[PlanFacts](VersionUnknown, "%s: %v", name, err)
		}
		if n.kind != "" {
			nodes = append(nodes, n)
		}
	}
	var next imageref.Version
	first := ""
	for _, n := range nodes {
		switch {
		case !n.wantsAPI:
		case first == "":
			next, first = n.wantAPI, n.name
		case n.wantAPI != next:
			return hook.Denied[PlanFacts](VersionsDiffer, "the config names the API server %s for %s and %s for %s; deliver one version at a time", next.Release(), first, n.wantAPI.Release(), n.name)
		}
	}
	bounded := false
	for _, n := range nodes {
		bounded = bounded || first != "" && n.api != (imageref.Version{}) && n.api != next
	}
	if !bounded {
		return checkKubelets(nodes)
	}
	if r := checkAPIServer(nodes, next, a.Flags.AllowDowngrade); r != nil {
		return *r
	}
	return hook.OK(PlanFacts{Stages: stagesOf(nodes, next)}, "the API server goes to %s", next.Release())
}

// readPlanNode reads the versions of a node from the plan's arguments.
func readPlanNode(name string, p PlanNode) (planNode, error) {
	f, err := p.facts()
	if err != nil {
		return planNode{}, fmt.Errorf("its facts: %w", err)
	}
	n := planNode{name: name, kind: f.Kind}
	if v := f.Versions.APIServer; v != "" {
		if n.api, err = imageref.ParseVersion(v); err != nil {
			return n, fmt.Errorf("the API server it runs: %w", err)
		}
	}
	if v := f.Versions.Kubelet; v != "" {
		if n.kubelet, err = imageref.ParseVersion(v); err != nil {
			return n, fmt.Errorf("the kubelet it runs: %w", err)
		}
	}
	if n.wantAPI, n.wantsAPI, err = apiServerIn(p.Desired.Config.Documents); err != nil {
		return n, fmt.Errorf("its config: %w", err)
	}
	if v := p.Desired.Image.Kubernetes; v != "" && v != p.Running.Image.Kubernetes {
		kubelet, err := imageref.ParseVersion(v)
		if err != nil {
			return n, fmt.Errorf("the image's kubelet: %w", err)
		}
		n.newKubelet = &kubelet
	}
	return n, nil
}

// apiServerIn returns the version of the API server in the Cluster document of docs, or false
// without a Cluster document.
func apiServerIn(docs []Document) (imageref.Version, bool, error) {
	for _, d := range docs {
		if d.APIVersion != translate.API || d.Kind != "Cluster" {
			continue
		}
		images, _ := d.Spec["images"].(map[string]any)
		ref, _ := images["apiServer"].(string)
		v, err := k8s.Images{KubeAPIServer: ref}.APIServerVersion()
		return v, err == nil, err
	}
	return imageref.Version{}, false, nil
}

// extreme returns the node with the oldest version, or with newest the newest, of what pick reads.
// It only looks at nodes of the type kind, or at all if kind is "". On a tie the first name wins.
// It returns nil if there is no such node with a known version.
func extreme(nodes []planNode, kind string, pick func(planNode) imageref.Version, newest bool) *planNode {
	var best *planNode
	for i := range nodes {
		n := &nodes[i]
		if kind != "" && n.kind != kind || pick(*n) == (imageref.Version{}) {
			continue
		}
		if best == nil {
			best = n
			continue
		}
		d := pick(*n).Minors(pick(*best))
		if newest && d > 0 || !newest && d < 0 {
			best = n
		}
	}
	return best
}

func apiServer(n planNode) imageref.Version { return n.api }

// runsMinor reports whether a node of the type kind runs an API server of the same minor release as
// v.
func runsMinor(nodes []planNode, kind string, v imageref.Version) bool {
	return slices.ContainsFunc(nodes, func(n planNode) bool {
		return n.kind == kind && n.api != (imageref.Version{}) && n.api.Major == v.Major && n.api.Minor == v.Minor
	})
}

// kubeletAfter returns the kubelet the node will have after the run.
func kubeletAfter(n planNode) imageref.Version {
	if n.newKubelet != nil {
		return *n.newKubelet
	}
	return n.kubelet
}

// checkKubelets refuses an image whose kubelet has a newer minor release than the oldest API server
// of the control planes, or another major version.
func checkKubelets(nodes []planNode) hook.Result[PlanFacts] {
	oldest := extreme(nodes, ControlPlane, apiServer, false)
	if oldest == nil {
		return hook.OK(PlanFacts{Stages: []PlanStage{}}, "the API server stays")
	}
	api := oldest.api
	for _, n := range nodes {
		switch v := n.newKubelet; {
		case v == nil:
		case v.Major != api.Major:
			return hook.Denied[PlanFacts](MajorDiffers, "%s: the image's kubelet %s is of Kubernetes %d, and the API server %s that %s runs, the oldest of the cluster, of Kubernetes %d; a kubelet and its API server are of one major release", n.name, v.Release(), v.Major, api.Release(), oldest.name, api.Major)
		case v.Minors(api) > 0:
			return hook.Denied[PlanFacts](KubeletNewer, "%s: the image's kubelet %s would be newer than the API server %s that %s runs, the oldest of the cluster; upgrade the control plane first: name the new release's images in the Cluster document and deliver it with chalkctl config apply", n.name, v.Release(), api.Release(), oldest.name)
		}
	}
	return hook.OK(PlanFacts{Stages: []PlanStage{}}, "the API server stays")
}

// checkAPIServer checks the API server next against the version skew policy, using what the nodes
// run and the kubelets they will get. It returns nil if next is allowed.
func checkAPIServer(nodes []planNode, next imageref.Version, allowDowngrade bool) *hook.Result[PlanFacts] {
	deny := func(reason, format string, args ...any) *hook.Result[PlanFacts] {
		r := hook.Denied[PlanFacts](reason, format, args...)
		return &r
	}
	for _, n := range nodes {
		if (n.api != imageref.Version{} && n.api.Major != next.Major) || (n.kubelet != imageref.Version{} && n.kubelet.Major != next.Major) {
			return deny(MajorDiffers, "images.apiServer: %s is of Kubernetes %d, and %s runs the API server %s and the kubelet %s", next, next.Major, n.name, n.api.Release(), n.kubelet.Release())
		}
	}
	if oldest := extreme(nodes, ControlPlane, apiServer, false); oldest != nil {
		if d := next.Minors(oldest.api); d > 1 {
			return deny(MinorSkipped, "images.apiServer: %s is %d minors newer than the API server %s that %s runs; a cluster's API servers may be at most one minor apart, so upgrade one minor at a time", next, d, oldest.api.MinorString(), oldest.name)
		}
	}
	if newest := extreme(nodes, ControlPlane, apiServer, true); newest != nil {
		switch d := newest.api.Minors(next); {
		case d > 1:
			return deny(MinorSkipped, "images.apiServer: %s is %d minors older than the API server %s that %s runs; a cluster's API servers may be at most one minor apart", next, d, newest.api.MinorString(), newest.name)
		case d > 0 && !allowDowngrade:
			return deny(DowngradeUnsupported, "images.apiServer: %s is older than the API server %s that %s runs, a minor downgrade, which etcd and the API server's storage versions do not support; pass --set k8s.allowDowngrade=true only to undo an upgrade that some control planes have not reached", next, newest.api.MinorString(), newest.name)
		case d > 0 && !runsMinor(nodes, ControlPlane, next):
			return deny(DowngradeUnsupported, "images.apiServer: %s is older than the API server %s that %s runs, a minor downgrade, which etcd and the API server's storage versions do not support, and no control plane runs %s; --set k8s.allowDowngrade=true only undoes an upgrade that some control planes have not reached", next, newest.api.MinorString(), newest.name, next.MinorString())
		}
	}
	if newest := extreme(nodes, "", kubeletAfter, true); newest != nil && kubeletAfter(*newest).Minors(next) > 0 {
		return deny(KubeletNewer, "images.apiServer: %s is older than the kubelet %s that %s runs; a kubelet must not be newer than the API server", next, kubeletAfter(*newest).MinorString(), newest.name)
	}
	if oldest := extreme(nodes, "", kubeletAfter, false); oldest != nil {
		if d := next.Minors(kubeletAfter(*oldest)); d > 3 {
			return deny(KubeletTooOld, "images.apiServer: %s is %d minors newer than the kubelet %s that %s runs; a kubelet may be at most three minors older than the API server, so upgrade the nodes' images first", next, d, kubeletAfter(*oldest).MinorString(), oldest.name)
		}
	}
	return nil
}

// stagesOf returns the stages that move the cluster to the API server next. Kubernetes's version
// skew policy requires the control planes to go first and the other nodes to follow once every
// control plane runs it. If the new kubelets would be newer than the running API servers, the
// control planes first get only the config, and then every node gets its image.
func stagesOf(nodes []planNode, next imageref.Version) []PlanStage {
	image, ahead := "running", false
	oldest := extreme(nodes, ControlPlane, apiServer, false)
	for _, n := range nodes {
		if n.newKubelet != nil {
			image = "desired"
			ahead = ahead || oldest != nil && n.newKubelet.Minors(oldest.api) > 0
		}
	}
	versions := map[string]any{"apiServer": next.Release()}
	if ahead {
		return []PlanStage{
			{Name: "control-plane", Select: "role.coordinator", Config: "desired", Image: "running", Done: atNewAPIServer, Versions: versions},
			{Name: "kubelets", Select: "true", Config: "desired", Image: image, Requires: atNewAPIServer, Versions: versions},
		}
	}
	return []PlanStage{
		{Name: "control-plane", Select: "role.coordinator", Config: "desired", Image: image, Done: atNewAPIServer, Versions: versions},
		{Name: "nodes", Select: "!role.coordinator", Config: "desired", Image: image, Requires: atNewAPIServer, Versions: versions},
	}
}
