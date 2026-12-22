// Package rollout makes the k8s flavor's decisions during a rollout, which its hooks return:
// whether etcd keeps its quorum, how a change is split into stages, and whether a node's components
// run what it was given. The functions depend only on their arguments, so that unit tests and
// simulations can run the same decisions.
package rollout

import (
	"fmt"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Reasons of the rollout hooks' DENIED answers.
const (
	EmptyDirVolumes      = "EMPTYDIR_VOLUMES"
	DrainFailed          = "DRAIN_FAILED"
	DowngradeUnsupported = "DOWNGRADE_UNSUPPORTED"
	MinorSkipped         = "MINOR_SKIPPED"
	MajorDiffers         = "MAJOR_DIFFERS"
	KubeletNewer         = "KUBELET_NEWER"
	KubeletTooOld        = "KUBELET_TOO_OLD"
	VersionsDiffer       = "VERSIONS_DIFFER"
	VersionUnknown       = "VERSION_UNKNOWN"
)

// PlanReasons are the reasons of the plan hook's DENIED answers.
var PlanReasons = []string{VersionsDiffer, MajorDiffers, MinorSkipped, DowngradeUnsupported, KubeletNewer, KubeletTooOld, VersionUnknown}

// QuorumArgs are the arguments of etcd-quorum: a node and whether it reboots (Reboot) or only
// restarts its API server.
type QuorumArgs struct {
	Node   string `json:"node"`
	Reboot bool   `json:"reboot"`
}

// Member is an etcd member as the etcd hooks return it: its ID in hex, its name (empty until it has
// started), the reason if it is unhealthy, and whether it is the leader.
type Member struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	PeerURLs  []string `json:"peerUrls"`
	Learner   bool     `json:"learner"`
	Unhealthy string   `json:"unhealthy,omitempty"`
	Leader    bool     `json:"leader"`
}

// How long etcd-quorum's RETRY answers wait: for a learner to be promoted, and for unhealthy
// members to come back.
const (
	learnerRetry   = 10 * time.Second
	unhealthyRetry = 5 * time.Second
)

// Quorum answers whether etcd keeps its quorum while a.Node reboots or restarts its API server. It
// answers OK if enough other voters are healthy or the node is not a member. It answers RETRY while
// a member is a learner or too few others are healthy.
//
// A rebooting voter still counts towards the quorum: with 4 voters, a reboot needs 3 healthy
// others. With fewer than three voters the quorum is always lost while one is down. Quorum does not
// deny that, because the descriptor's disruptive condition asks for --allow-disruption.
//
// reservationError says why etcd's restart reservation could not be read. Quorum then answers RETRY
// too, because a member that is about to restart for a certificate renewal may still count as
// healthy.
func Quorum(members []Member, reservationError string, a QuorumArgs) hook.Result[hook.None] {
	if reservationError != "" {
		return hook.Retry[hook.None](unhealthyRetry, "cannot read etcd's restart reservation: %s", reservationError)
	}
	retry, message := KeepsQuorum(members, a)
	if retry > 0 {
		return hook.Retry[hook.None](retry, "%s", message)
	}
	return hook.OK(hook.None{}, "%s", message)
}

// KeepsQuorum makes the decision for Quorum. It returns how long to wait before asking again, zero
// if etcd keeps its quorum, and the reason.
func KeepsQuorum(members []Member, a QuorumArgs) (retry time.Duration, message string) {
	voters, healthy, own := 0, 0, false
	var down []string
	for _, m := range members {
		switch {
		case m.Learner:
			return learnerRetry, fmt.Sprintf("etcd member %s is a learner yet; it joins first", memberName(m))
		case m.Name == a.Node:
			own = true
		case m.Unhealthy == "":
			healthy++
		default:
			down = append(down, fmt.Sprintf("; %s: %s", memberName(m), m.Unhealthy))
		}
		voters++
	}
	quorum := voters/2 + 1
	switch {
	case !own:
		// The node runs no etcd member, so etcd is not affected.
		return 0, fmt.Sprintf("%s is no etcd member", a.Node)
	case voters-1 < quorum:
		if !a.Reboot {
			return 0, fmt.Sprintf("etcd has %s; the API server of %s restarts", strs.Count(voters, "voter"), a.Node)
		}
		return 0, fmt.Sprintf("etcd has %s, and without %s fewer than the %d its quorum needs", strs.Count(voters, "voter"), a.Node, quorum)
	case healthy < quorum:
		return unhealthyRetry, fmt.Sprintf("without %s etcd has %s of %d, fewer than the %d its quorum needs%s", a.Node, strs.Count(healthy, "healthy voter"), voters, quorum, strings.Join(down, ""))
	}
	return 0, fmt.Sprintf("without %s etcd has %s of %d", a.Node, strs.Count(healthy, "healthy voter"), voters)
}

// memberName returns a member's name, or its ID if it has not started yet.
func memberName(m Member) string {
	if m.Name == "" {
		return fmt.Sprintf("%s (not started)", m.ID)
	}
	return m.Name
}
