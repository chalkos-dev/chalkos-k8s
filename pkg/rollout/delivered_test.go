package rollout

import (
	"strings"
	"testing"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// Messages the kubelet gives when a Node is not Ready: for the container network, as in a cluster
// without a CNI, and for the container runtime.
const (
	networkNotReady = "container runtime network not ready: NetworkReady=false reason:NetworkPluginNotReady message:Network plugin returns error: cni plugin not initialized"
	runtimeNotReady = "container runtime not ready: RuntimeReady=false reason:RuntimeNotReady message:the runtime does not answer"
)

// TestNetworkOnly proves that a Node passes if only its container network is not ready. Any other
// cause fails, also in addition to the network.
func TestNetworkOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		reason, message string
		want            bool
	}{
		"the network alone":             {"KubeletNotReady", networkNotReady, true},
		"another cause":                 {"KubeletNotReady", runtimeNotReady, false},
		"the network and another cause": {"KubeletNotReady", "[" + runtimeNotReady + ", " + networkNotReady + "]", false},
		"not the kubelet's":             {"NodeStatusUnknown", networkNotReady, false},
		"no message":                    {"KubeletNotReady", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := networkOnly(tc.reason, tc.message); got != tc.want {
				t.Errorf("networkOnly = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestComponentsCurrent(t *testing.T) {
	for name, tc := range map[string]struct {
		status Components
		want   string
	}{
		"preparing": {Components{Kind: k8s.KindControlPlane, Phase: "preparing"}, ""},
		"not Ready": {Components{Kind: k8s.KindWorker, Phase: "joined", NodeReady: "False"}, "its Node is not Ready: False"},
		"waiting for a CNI": {Components{Kind: k8s.KindControlPlane, Phase: "bootstrapped", NodeReady: "False", NodeReadyReason: "KubeletNotReady", NodeReadyMessage: networkNotReady,
			ControlPlanePods: "current", ControlPlanePodsCurrent: true}, ""},
		"waiting for a CNI, pods behind": {Components{Kind: k8s.KindControlPlane, Phase: "bootstrapped", NodeReady: "False", NodeReadyReason: "KubeletNotReady", NodeReadyMessage: networkNotReady,
			ControlPlanePods: "kube-apiserver is not Ready"}, "its control plane: kube-apiserver is not Ready"},
		"not Ready for another reason": {Components{Kind: k8s.KindWorker, Phase: "joined", NodeReady: "False", NodeReadyReason: "KubeletNotReady", NodeReadyMessage: runtimeNotReady},
			"its Node is not Ready: False: " + runtimeNotReady},
		"pods behind": {Components{Kind: k8s.KindControlPlane, Phase: "bootstrapped", NodeReady: "True", ControlPlanePods: "kube-scheduler is not Ready"},
			"its control plane: kube-scheduler is not Ready"},
		"current":        {Components{Kind: k8s.KindControlPlane, Phase: "bootstrapped", NodeReady: "True", ControlPlanePods: "current", ControlPlanePodsCurrent: true}, ""},
		"a Ready worker": {Components{Kind: k8s.KindWorker, Phase: "joined", NodeReady: "True"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := ComponentsCurrent(tc.status)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestControlPlaneOnFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		status OnFiles
		want   string
	}{
		"preparing":          {OnFiles{Phase: "preparing", State: "preparing"}, "its Kubernetes files: preparing"},
		"preparation failed": {OnFiles{Phase: "preparation-failed", State: "preparation failed: no address"}, "its Kubernetes files: preparation failed: no address"},
		"waiting to join":    {OnFiles{Phase: "waiting", State: "waiting"}, ""},
		"old pods": {OnFiles{Phase: "bootstrapped", State: "bootstrapped", ControlPlane: "etcd runs on files the node replaced"},
			"its control plane: etcd runs on files the node replaced"},
		"current": {OnFiles{Phase: "bootstrapped", State: "bootstrapped", ControlPlane: "current", ControlPlaneCurrent: true}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := ControlPlaneOnFiles(tc.status)
			if (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
