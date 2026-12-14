package hooks

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/hook/display"
)

// statusTimeout is the status hook's budget: the agent's report, with its one request to etcd.
const statusTimeout = agent.DefaultEtcdTimeout + 15*time.Second

// status answers the node's section of chalkctl status and its tab on the console: its part in
// its cluster, the versions it runs, its VIP, its part in etcd, its pods that do not run and its
// BGP sessions. An agent that does not answer within the hook's budget is a problem block.
func (h *Hooks) status(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[display.Status] {
	var st display.Status
	var s agent.StatusAnswer
	if err := askWithin(ctx, statusTimeout, h.o.Socket, http.MethodGet, "/status", nil, &s); err != nil {
		st.Blocks = []display.Block{{Line: "kubernetes: unknown: the agent does not answer: " + err.Error(), Problem: true}}
	} else {
		st = StatusBlocks(s)
	}
	if b, ok := h.bgpBlock(ctx); ok {
		st.Blocks = append(st.Blocks, b)
	}
	return hook.OK(st, "")
}

// StatusBlocks are the display blocks of the node's status. Each problem is a block of its own,
// whose line names it in the summary of chalkctl status: a failed preparation or missing etcd
// data, a Node that is not Ready, a control plane behind its config, an etcd member that does not
// answer, other members reached from an address etcd refuses, and pods that do not run.
func StatusBlocks(s agent.StatusAnswer) display.Status {
	if s.Phase == agent.PhaseNoCluster {
		return display.Status{Blocks: []display.Block{{Line: "kubernetes: " + s.State}}}
	}
	blocks := []display.Block{{
		Line:    fmt.Sprintf("kubernetes: %s, %s", kindName(s.Kind), s.State),
		Problem: s.Phase == agent.PhasePreparationFailed || s.Phase == agent.PhaseEtcdDataMissing,
	}}
	if s.NodeReady != "" {
		line := "node ready: " + s.NodeReady
		if why := readyWhy(s.Status); s.NodeReady != "True" && why != "" {
			line += " (" + why + ")"
		}
		blocks = append(blocks, display.Block{Line: line, Problem: s.NodeReady != "True"})
	}
	versions := fmt.Sprintf("versions: API server %s, kubelet %s", cmp.Or(s.APIServerVersion, "unknown"), cmp.Or(s.KubeletVersion, "unknown"))
	if s.ControlPlanePods != "" {
		versions += ", control-plane pods " + s.ControlPlanePods
	}
	blocks = append(blocks, display.Block{Line: versions, Problem: s.ControlPlanePods != "" && s.ControlPlanePods != "current"})
	if s.ControlPlane != "" {
		blocks = append(blocks, display.Block{Line: "control plane: " + s.ControlPlane, Problem: !s.ControlPlaneCurrent})
	}
	if s.VIP != "" {
		blocks = append(blocks, display.Block{Line: "vip: " + s.VIP, Problem: strings.HasPrefix(s.VIP, "unknown")})
	}
	switch {
	case s.EtcdError != "":
		blocks = append(blocks, display.Block{Line: "etcd: unknown: " + s.EtcdError, Problem: true})
	case s.Etcd != nil:
		blocks = append(blocks, display.Block{Line: "etcd: " + etcdLine(*s.Etcd)})
	}
	switch {
	case s.RetiredError != "":
		blocks = append(blocks, display.Block{Line: "retired names: unknown: " + s.RetiredError, Problem: true})
	case s.Retired != nil && len(s.Retired.Names) > 0:
		line := "retired names: " + strings.Join(s.Retired.Names, ", ")
		// Retired names are never dropped, so a list past four fifths of its room is a problem.
		full := s.Retired.Length*5 > s.Retired.Capacity*4
		if full {
			line += fmt.Sprintf("; the list is %d%% full", s.Retired.Length*100/s.Retired.Capacity)
		}
		blocks = append(blocks, display.Block{Line: line, Problem: full})
	}
	if len(s.WrongSources) > 0 {
		t := &display.Table{Columns: []string{"PEER", "ADDRESS", "SOURCE", "NODE ADDRESS"}}
		for _, w := range s.WrongSources {
			t.Rows = append(t.Rows, []string{w.Peer, w.Address, w.Source, cmp.Or(w.NodeAddress, "-")})
		}
		line := "source address: reaches etcd peers from an address its certificates lack, which etcd refuses; see " + agent.SourceAddressDocs
		blocks = append(blocks, display.Block{Line: line, Table: t, Problem: true})
	}
	switch {
	case s.PodsError != "":
		blocks = append(blocks, display.Block{Line: "pods: unknown: " + s.PodsError, Problem: true})
	case len(s.PodsNotRunning) > 0:
		t := &display.Table{Columns: []string{"POD", "PHASE", "REASON"}}
		for _, p := range s.PodsNotRunning {
			t.Rows = append(t.Rows, []string{p.Namespace + "/" + p.Name, p.Phase, cmp.Or(p.Reason, "-")})
		}
		if more := s.PodsNotRunningTotal - len(s.PodsNotRunning); more > 0 {
			t.Rows = append(t.Rows, []string{"and " + strconv.Itoa(more) + " more", "", ""})
		}
		blocks = append(blocks, display.Block{Line: fmt.Sprintf("%d pods not running:", s.PodsNotRunningTotal), Table: t, Problem: true})
	}
	return display.Status{Blocks: blocks}
}

// etcdLine says what the node's member is in etcd and the cluster's ID.
func etcdLine(e agent.EtcdFact) string {
	what := "voter"
	switch {
	case !e.Member:
		return "no member"
	case e.Learner:
		what = "learner"
	}
	if e.Leader {
		what += ", leader"
	}
	return what + ", cluster " + e.ClusterID
}

// readyWhy is the reason and the message of the Node's Ready condition, joined by a colon when
// both are set.
func readyWhy(s agent.Status) string {
	if s.NodeReadyReason != "" && s.NodeReadyMessage != "" {
		return s.NodeReadyReason + ": " + s.NodeReadyMessage
	}
	return s.NodeReadyReason + s.NodeReadyMessage
}
