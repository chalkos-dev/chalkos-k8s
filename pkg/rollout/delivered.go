package rollout

import (
	"errors"
	"fmt"
	"strings"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// Components is the part of a node's status that ComponentsCurrent reads: its type and phase, and
// its Node's Ready condition with reason and message. For a control plane it also says whether the
// static pods run what the config names, and describes what they run.
type Components struct {
	Kind, Phase                                  string
	NodeReady, NodeReadyReason, NodeReadyMessage string
	ControlPlanePods                             string
	ControlPlanePodsCurrent                      bool
}

// ComponentsCurrent checks that a node's Node is Ready, or not Ready only because of its container
// network. On a control plane it also checks that the static pods are Ready and run the images in
// the config. It checks nothing on a node that is not part of the cluster yet, such as a control
// plane waiting for the bootstrap. The kubelet's own health is checked elsewhere, before the trial
// is confirmed.
func ComponentsCurrent(c Components) error {
	if c.Phase != "bootstrapped" && c.Phase != "joined" {
		return nil
	}
	switch ready := c.NodeReady; {
	case ready == "True":
	case ready == "False" && networkOnly(c.NodeReadyReason, c.NodeReadyMessage):
		// In a cluster without a CNI, Nodes stay NotReady until one is installed. The static pods
		// use the host's network, so they come up anyway.
	case c.NodeReadyMessage != "":
		return fmt.Errorf("its Node is not Ready: %s: %s", ready, c.NodeReadyMessage)
	default:
		return fmt.Errorf("its Node is not Ready: %s", ready)
	}
	if c.Kind == k8s.KindControlPlane && !c.ControlPlanePodsCurrent {
		return errors.New("its control plane: " + c.ControlPlanePods)
	}
	return nil
}

// OnFiles is the part of a control plane's status that ControlPlaneOnFiles reads: its phase, that
// phase in words, whether the control plane runs on the node's current files, and what is wrong if
// it does not.
type OnFiles struct {
	Phase, State        string
	ControlPlane        string
	ControlPlaneCurrent bool
}

// ControlPlaneOnFiles checks that a control plane has prepared its files and that its static pods
// run on them. A rotation changes the files but no image, so until the kubelet replaces the old
// pods, ComponentsCurrent passes. Like ComponentsCurrent, it checks nothing on a control plane that
// is not part of the cluster yet.
func ControlPlaneOnFiles(c OnFiles) error {
	switch c.Phase {
	case "preparing", "preparation-failed":
		return errors.New("its Kubernetes files: " + c.State)
	case "bootstrapped":
		if !c.ControlPlaneCurrent {
			return errors.New("its control plane: " + c.ControlPlane)
		}
	}
	return nil
}

// networkOnly reports whether a Node is not Ready only because of its container network, as in a
// cluster without a CNI. reason and message are those of the kubelet's Ready condition. The message
// marks the network's cause with NetworkReady=false and puts several causes in brackets, so a
// single cause with that marker means only the network.
func networkOnly(reason, message string) bool {
	return reason == "KubeletNotReady" && !strings.HasPrefix(message, "[") && strings.Contains(message, "NetworkReady=false")
}
