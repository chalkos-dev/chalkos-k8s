package rollout

import (
	"fmt"
	"strings"

	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// EtcdHealth is the answer of etcd-health. The descriptor's health check reads it as facts.etcd.
type EtcdHealth struct {
	Etcd EtcdHealthFacts `json:"etcd"`
}

// EtcdHealthFacts are etcd's voters and learners with their health, the leader ("" without one) and
// the cluster's ID as 16 hex digits.
type EtcdHealthFacts struct {
	Voters    []MemberHealth `json:"voters"`
	Learners  []MemberHealth `json:"learners"`
	Leader    string         `json:"leader"`
	ClusterID string         `json:"clusterId"`
}

// MemberHealth is an etcd member's name and health, with the reason if it is unhealthy.
type MemberHealth struct {
	Name      string `json:"name"`
	Healthy   bool   `json:"healthy"`
	Unhealthy string `json:"unhealthy,omitempty"`
}

// NewEtcdHealth returns the health of the members.
func NewEtcdHealth(members []Member, clusterID string) EtcdHealth {
	h := EtcdHealth{Etcd: EtcdHealthFacts{Voters: []MemberHealth{}, Learners: []MemberHealth{}, ClusterID: clusterID}}
	for _, m := range members {
		mh := MemberHealth{Name: memberName(m), Healthy: m.Unhealthy == "", Unhealthy: m.Unhealthy}
		if m.Learner {
			h.Etcd.Learners = append(h.Etcd.Learners, mh)
			continue
		}
		h.Etcd.Voters = append(h.Etcd.Voters, mh)
		if m.Leader {
			h.Etcd.Leader = mh.Name
		}
	}
	return h
}

// APIServers is the answer of api-servers: the API server of each control plane, as seen in its
// mirror pod, and each Node's readiness.
type APIServers struct {
	APIServers []APIServer `json:"apiServers"`
	Nodes      []NodeReady `json:"nodes"`
}

// APIServer is the API server of a control plane: whether its pod is Ready, and the release in its
// image reference.
type APIServer struct {
	Node    string `json:"node"`
	Ready   bool   `json:"ready"`
	Version string `json:"version"`
}

// NodeReady says whether a Node's Ready condition is True.
type NodeReady struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// DrainArgs are the arguments of drain: the Node, whether to evict pods with emptyDir volumes too,
// and how long to wait for the pods, as a Go duration. The default is five minutes.
type DrainArgs struct {
	Node           string `json:"node"`
	DeleteEmptyDir bool   `json:"deleteEmptyDir,omitempty"`
	Timeout        string `json:"timeout,omitempty"`
}

// Drained is the answer of drain: whether the Node has the mark of an upgrade's cordon, and its
// pods as namespace/name: those evicted, those kept, and those without a controller.
type Drained struct {
	Marked    bool     `json:"marked"`
	Evicted   []string `json:"evicted"`
	Kept      []string `json:"kept"`
	Unmanaged []string `json:"unmanaged"`
}

// DrainMessage describes a successful drain: the cordon, the pods evicted and kept, and the pods
// without a controller, which nothing starts on another node.
func DrainMessage(d Drained) string {
	cordon := "cordoned"
	if !d.Marked {
		cordon = "was cordoned before and stays so"
	}
	msg := fmt.Sprintf("%s, evicted %s, kept %d", cordon, strs.Count(len(d.Evicted), "pod"), len(d.Kept)+len(d.Unmanaged))
	if len(d.Unmanaged) > 0 {
		msg += fmt.Sprintf("; keeps pods without a controller: %s; nothing starts them elsewhere, and they are deleted for good if the node stays down longer than their tolerations allow", strings.Join(d.Unmanaged, ", "))
	}
	return msg
}

// NodeArgs name a Node.
type NodeArgs struct {
	Node string `json:"node"`
}

// Uncordoned is the answer of uncordon: whether the Node had been cordoned by an upgrade and is now
// schedulable again.
type Uncordoned struct {
	Uncordoned bool `json:"uncordoned"`
}

// MoveLeaderArgs are the arguments of etcd-move-leader: the member that gives up etcd's leadership,
// and the member that takes it. The default is the first healthy voter.
type MoveLeaderArgs struct {
	Away   string `json:"away"`
	Leader string `json:"leader"`
}

// VIPReleased is the answer of vip-release: whether the node held the VIPs. If it did, another
// control plane has them now, unless none is healthy.
type VIPReleased struct {
	Released bool `json:"released"`
}

// VIPResumed is the answer of vip-resume: whether the node had stood down from the VIP election.
type VIPResumed struct {
	Resumed bool `json:"resumed"`
}

// Moved is the answer of etcd-move-leader: the current leader. If Away was not the leader, nothing
// changed.
type Moved struct {
	Leader string `json:"leader"`
}
