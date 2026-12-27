package hooks

import (
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	hookv1 "github.com/chalkos-dev/chalkos/pkg/api/hook/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// TestEtcdHooks proves that etcd-members lists the members as rows and that etcd-leave and
// etcd-remove-member pass their arguments to the agent. A refusal of the agent becomes DENIED with
// its reason, any other failure RETRY.
func TestEtcdHooks(t *testing.T) {
	var removed, left map[string]any
	socket := serveAgent(t, map[string]any{
		"GET /etcd/members": []agent.EtcdMember{
			{Name: "cp1", ID: "8f3a1c62d0e94b17", Leader: true},
			{Name: "cp2", ID: "2d01aa7c5b3e9f04", Learner: true, Unhealthy: "no answer"},
		},
		"POST /etcd/remove-member": func(body map[string]any) any {
			removed = body
			return agent.EtcdMember{Name: "cp2", ID: "2d01aa7c5b3e9f04"}
		},
		"POST /etcd/leave": func(body map[string]any) any {
			left = body
			return struct{}{}
		},
	})
	r := run(t, socket, "etcd-members")
	members, _ := r.GetFacts().AsMap()["members"].([]any)
	if !ok(r) || len(members) != 2 || r.GetMessage() != "members: 2" {
		t.Fatalf("etcd-members: %v", r)
	}
	cp1, cp2 := members[0].(map[string]any), members[1].(map[string]any)
	if cp1["voter"] != true || cp1["leader"] != true || cp1["healthy"] != true || cp2["voter"] != false || cp2["healthy"] != false || cp2["problem"] != "no answer" {
		t.Errorf("etcd-members rows: %v", members)
	}
	r = runWith(t, socket, "etcd-remove-member", map[string]any{"member": "cp2", "ignoreQuorum": true, "leader": "cp1"})
	if !ok(r) || r.GetMessage() != "removed the etcd member cp2 (2d01aa7c5b3e9f04)" ||
		removed["member"] != "cp2" || removed["ignoreQuorum"] != true || removed["leader"] != "cp1" {
		t.Errorf("etcd-remove-member: %v, asked %v", r, removed)
	}
	r = runWith(t, socket, "etcd-leave", map[string]any{"throughOthers": true, "leader": "cp2"})
	if !ok(r) || r.GetMessage() != "cp1 left etcd; reinstall it to join the cluster again" || left["throughOthers"] != true || left["leader"] != "cp2" {
		t.Errorf("etcd-leave: %v, asked %v", r, left)
	}

	since := time.Date(2026, 12, 11, 9, 14, 5, 0, time.UTC)
	var unlocked map[string]any
	locked := serveAgent(t, map[string]any{
		"GET /etcd/restart": agent.RestartLock{Holder: "cp2", Since: since, TTL: "27m13s", Lease: "30m0s", LeaseID: "694d7b2c1e0a5f13"},
		"POST /etcd/restart/unlock": func(body map[string]any) any {
			unlocked = body
			return agent.RestartUnlocked{Deleted: true, Holder: "cp2"}
		},
	})
	if r := run(t, locked, "etcd-restart-lock"); !ok(r) || r.GetMessage() != "cp2 holds etcd's restart reservation since 2026-12-11T09:14:05Z, for 27m13s more at most (lease 694d7b2c1e0a5f13 of 30m0s)" {
		t.Errorf("etcd-restart-lock: %v", r)
	}
	unlock := map[string]any{"holder": "cp2", "lease": "694d7b2c1e0a5f13"}
	if r := runWith(t, locked, "etcd-restart-unlock", unlock); !ok(r) || r.GetMessage() != "deleted etcd's restart reservation of cp2" || unlocked["holder"] != "cp2" || unlocked["lease"] != "694d7b2c1e0a5f13" {
		t.Errorf("etcd-restart-unlock: %v, asked %v", r, unlocked)
	}
	free := serveAgent(t, map[string]any{
		"GET /etcd/restart":         agent.RestartLock{},
		"POST /etcd/restart/unlock": agent.RestartUnlocked{},
	})
	if r := run(t, free, "etcd-restart-lock"); !ok(r) || r.GetMessage() != "no one holds etcd's restart reservation" {
		t.Errorf("etcd-restart-lock of none: %v", r)
	}
	if r := runWith(t, free, "etcd-restart-unlock", unlock); !ok(r) || r.GetMessage() != "no one holds etcd's restart reservation" {
		t.Errorf("etcd-restart-unlock of none: %v", r)
	}

	refusing := serveAgent(t, map[string]any{
		"POST /etcd/leave": &agent.Refusal{Reason: agent.ReasonQuorum, Message: "the voters left keep no quorum"},
	})
	if r := runWith(t, refusing, "etcd-leave", map[string]any{"throughOthers": false, "leader": ""}); !denied(r, agent.ReasonQuorum) || r.GetMessage() != "the voters left keep no quorum" {
		t.Errorf("etcd-leave the agent refuses: %v", r)
	}
	if r := run(t, refusing, "etcd-members"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY {
		t.Errorf("etcd-members the agent fails: %v", r)
	}
}

// TestEtcdRecoverHook proves that etcd-recover passes the lost members to the agent and names the ones
// it removed. A refusal of the agent becomes DENIED with its reason. While the recovery runs, the hook
// answers RETRY with its step, and chalkctl asks again.
func TestEtcdRecoverHook(t *testing.T) {
	var asked map[string]any
	socket := serveAgent(t, map[string]any{
		"POST /etcd/recover": func(body map[string]any) any {
			asked = body
			return agent.RecoverAnswer{
				Member:    agent.EtcdMember{Name: "cp1", ID: "2d01aa7c5b3e9f04", Leader: true},
				ClusterID: "8f3a1c62d0e94b17",
				Removed:   []agent.EtcdMember{{Name: "cp2", ID: "5b7c"}, {ID: "694d7b2c1e0a5f13"}},
			}
		},
	})
	args := map[string]any{"lost": []any{"cp2", "694d7b2c1e0a5f13"}}
	r := runWith(t, socket, "etcd-recover", args)
	if !ok(r) || r.GetMessage() != "etcd 8f3a1c62d0e94b17 runs on cp1 alone; removed cp2 and 694d7b2c1e0a5f13; reinstall their machines before they join again, and never start their old disks" {
		t.Errorf("etcd-recover: %v", r)
	}
	if lost, _ := asked["lost"].([]any); !slices.Equal(lost, args["lost"].([]any)) {
		t.Errorf("asked the agent %v, want %v", asked, args)
	}
	if facts := r.GetFacts().AsMap(); facts["clusterId"] != "8f3a1c62d0e94b17" || len(facts["removed"].([]any)) != 2 {
		t.Errorf("etcd-recover's facts: %v", facts)
	}

	for _, reason := range []string{agent.ReasonLearner, agent.ReasonMemberAnswers, agent.ReasonLostMembers, agent.ReasonRecoveryFailed} {
		refusing := serveAgent(t, map[string]any{"POST /etcd/recover": &agent.Refusal{Reason: reason, Message: "the agent's message"}})
		if r := runWith(t, refusing, "etcd-recover", args); !denied(r, reason) || r.GetMessage() != "the agent's message" {
			t.Errorf("etcd-recover the agent refuses with %s: %v", reason, r)
		}
	}

	const step = "the node is recovering etcd: stopping the control plane"
	path := filepath.Join(t.TempDir(), "agent.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error": "`+step+`"}`, http.StatusInternalServerError)
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { srv.Close() })
	if r := runWith(t, path, "etcd-recover", args); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || !strings.Contains(r.GetMessage(), step) {
		t.Errorf("etcd-recover while the recovery runs: %v, want RETRY with the step", r)
	}

	// The agent answers with the step before the hook's request ends.
	if ask := recoverTimeout - agentMargin; ask < agent.DefaultRecoverWait+5*time.Second {
		t.Errorf("etcd-recover's request to the agent ends after %v, too soon for the agent's wait of %v", ask, agent.DefaultRecoverWait)
	}
}

// TestHookBudgets proves that the hooks that ask the agent declare their timeouts. Each must end
// its request to the agent earlier, but leave the agent enough time for its own requests to etcd or
// the API server. The map want has the number of those requests for each hook.
func TestHookBudgets(t *testing.T) {
	want := map[string]int{"status": 1, "etcd-members": 1, "etcd-remove-member": 2, "etcd-leave": 2, "etcd-recover": 2,
		"etcd-quorum": 2, "etcd-health": 2, "api-servers": 1, "node-ready": 1, "components-current": 1,
		"drain": 2, "uncordon": 1, "etcd-move-leader": 1, "vip-release": 1, "vip-resume": 0, "revoke": 1,
		"etcd-restart-reserve": 1, "etcd-restart-release": 1, "etcd-restart-lock": 1, "etcd-restart-unlock": 1,
		"renew-kubelet-serving": 1, "restart-addons": 2, "reencrypt-secrets": 2, "token-secrets": 1, "encrypted-current": 2, "pods-trust-ca": 1, "tokens-current": 1}
	for _, h := range New(Options{}).Handlers() {
		requests, ok := want[h.Name()]
		if !ok {
			continue
		}
		budget := h.Schema().GetTimeout().AsDuration()
		if ask := budget - agentMargin; ask < time.Duration(requests)*agent.DefaultEtcdTimeout+5*time.Second {
			t.Errorf("%s: its request to the agent ends after %v, too soon for %d requests to etcd of %v", h.Name(), ask, requests, agent.DefaultEtcdTimeout)
		}
		delete(want, h.Name())
	}
	if len(want) > 0 {
		t.Errorf("no hooks %v", want)
	}
}
