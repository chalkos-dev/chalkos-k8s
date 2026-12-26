package hooks

import (
	"net/url"
	"strings"
	"testing"
	"time"

	hookv1 "github.com/chalkos-dev/chalkos/pkg/api/hook/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// TestRotationHooks proves that the rotations' hooks pass on the agent's answers: the kubelet's
// serving certificate, the restart of the add-ons, the Secrets of service-account tokens, and the
// rewrite and count of the encrypted objects.
func TestRotationHooks(t *testing.T) {
	socket := serveAgent(t, map[string]any{
		"POST /renew-kubelet-serving": struct{}{},
		"POST /restart-addons":        agent.Restarted{Restarted: []string{"kube-system/Deployment/coredns", "kube-flannel/DaemonSet/kube-flannel-ds"}, NotWaited: []string{"default/StatefulSet/db"}},
		"GET /token-secrets":          []string{"default/old-token"},
		"POST /reencrypt":             agent.Reencrypted{Rewritten: 3, Encrypted: agent.Encrypted{ByKey: map[string]uint64{"chalkos-2": 3}, Current: "chalkos-2"}},
		"GET /encrypted":              agent.Encrypted{ByKey: map[string]uint64{"chalkos-1": 2, "chalkos-2": 210}, Current: "chalkos-2"},
	})
	for hook, want := range map[string]string{
		"renew-kubelet-serving": "the kubelet requests a new serving certificate",
		"restart-addons":        "restarted 2 workloads; not waited for, as they update their pods only when deleted: default/StatefulSet/db",
		"token-secrets":         "1 token Secret",
		"reencrypt-secrets":     "rewrote 3 objects, every one encrypted with chalkos-2",
	} {
		if r := run(t, socket, hook); !ok(r) || r.GetMessage() != want {
			t.Errorf("%s: %v, want OK %q", hook, r, want)
		}
	}
	if r := run(t, socket, "encrypted-current"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "etcd holds 2 objects encrypted with another key than chalkos-2, which removing the old key would lose" {
		t.Errorf("encrypted-current with objects of the old key: %v", r)
	}

	current := serveAgent(t, map[string]any{
		"GET /encrypted":  agent.Encrypted{ByKey: map[string]uint64{"chalkos-2": 212}, Current: "chalkos-2"},
		"POST /reencrypt": agent.Reencrypted{Rewritten: 212, Encrypted: agent.Encrypted{ByKey: map[string]uint64{"chalkos-1": 1, "chalkos-2": 211}, Current: "chalkos-2"}},
	})
	if r := run(t, current, "encrypted-current"); !ok(r) || r.GetMessage() != "every encrypted object uses chalkos-2" {
		t.Errorf("encrypted-current: %v", r)
	}
	if r := run(t, current, "reencrypt-secrets"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY {
		t.Errorf("reencrypt-secrets that left an object under the old key: %v", r)
	}
}

// TestFinishGuards proves the answers of the finish guards. pods-trust-ca denies while pods from
// before the rotation run, and names ten of them. tokens-current denies while a Secret has a token
// of the old key, retries while kubelets still have to renew pods' tokens, and passes afterwards.
func TestFinishGuards(t *testing.T) {
	args := map[string]any{"switched": "2026-12-09T10:14:02.5Z"}
	pods := []string{"a/p0", "a/p1", "a/p2", "a/p3", "a/p4", "a/p5", "a/p6", "a/p7", "a/p8", "a/p9", "a/p10"}
	renewedBy := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	stale := serveAgent(t, map[string]any{
		"GET /pods-trust-ca": agent.PodsTrustCA{Pods: pods},
		"GET /tokens":        agent.Tokens{Pods: []string{"a/p0"}, RenewedBy: renewedBy, Secrets: []string{"default/old-token"}},
	})
	if r := run(t, stale, "pods-trust-ca"); !denied(r, ReasonNeedsRestart) ||
		!strings.Contains(r.GetMessage(), "(11 pods): a/p0, a/p1") || !strings.HasSuffix(r.GetMessage(), "a/p9 and 1 more") {
		t.Errorf("pods-trust-ca with pods from before the rotation: %v", r)
	}
	if r := runWith(t, stale, "tokens-current", args); !denied(r, ReasonRecreate) || !strings.HasSuffix(r.GetMessage(), "(1 Secret): default/old-token") {
		t.Errorf("tokens-current with a token Secret of the old key: %v", r)
	}

	renewing := serveAgent(t, map[string]any{
		"GET /tokens": agent.Tokens{Pods: []string{"a/p0", "b/p1"}, RenewedBy: renewedBy, Secrets: []string{}},
	})
	if r := runWith(t, renewing, "tokens-current", args); r.GetResult() != hookv1.RunResponse_RESULT_RETRY ||
		r.GetMessage() != "2 pods may hold projected tokens of the old key until "+renewedBy.Format(time.RFC3339)+", when their kubelets renew them" {
		t.Errorf("tokens-current while kubelets renew tokens: %v", r)
	}

	// The agent gets the time of the accept, or the zero time if the rotation has none.
	var accepted string
	current := serveAgent(t, map[string]any{
		"GET /pods-trust-ca": func(query url.Values) any {
			accepted = query.Get("accepted")
			return agent.PodsTrustCA{Pods: []string{}}
		},
		"GET /tokens": agent.Tokens{Pods: []string{}, Secrets: []string{}},
	})
	if r := run(t, current, "pods-trust-ca"); !ok(r) || accepted != "0001-01-01T00:00:00Z" {
		t.Errorf("pods-trust-ca without pods from before the rotation: %v, accepted %q", r, accepted)
	}
	if r := runWith(t, current, "pods-trust-ca", map[string]any{"accepted": "2026-12-09T10:10:01.5Z"}); !ok(r) || accepted != "2026-12-09T10:10:01.5Z" {
		t.Errorf("pods-trust-ca with the time of the accept: %v, accepted %q", r, accepted)
	}
	if r := runWith(t, current, "tokens-current", args); !ok(r) {
		t.Errorf("tokens-current without tokens of the old key: %v", r)
	}
}

// TestComponentsCurrentFiles checks the gate of a control plane's turn in a rotation. The old static
// pods are Ready and run the right images, but not on the files the rotation delivered. Only the
// argument files makes the hook wait for the new ones.
func TestComponentsCurrentFiles(t *testing.T) {
	files := map[string]any{"files": true}
	status := agent.StatusAnswer{Kind: kubernetes.KindControlPlane, Phase: agent.PhaseBootstrapped, NodeReady: "True", ControlPlanePods: "current", ControlPlanePodsCurrent: true,
		ControlPlane: "etcd runs on files the node replaced"}
	old := serveAgent(t, map[string]any{"GET /status": status})
	if r := runWith(t, old, "components-current", files); r.GetResult() != hookv1.RunResponse_RESULT_RETRY ||
		r.GetMessage() != "its control plane: etcd runs on files the node replaced" {
		t.Errorf("components-current on the old files: %v", r)
	}
	if r := run(t, old, "components-current"); !ok(r) {
		t.Errorf("components-current without files: %v", r)
	}
	status.ControlPlane, status.ControlPlaneCurrent = "current", true
	if r := runWith(t, serveAgent(t, map[string]any{"GET /status": status}), "components-current", files); !ok(r) {
		t.Errorf("components-current on the current files: %v", r)
	}
}

// TestComponentsCurrentAddons checks the gate of the last control plane in the rotation of the
// Kubernetes CAs. It waits while an add-on did not restart with the current CAs, or a pod from
// before the restart still runs. Without the argument addons, the hook does not ask for them.
func TestComponentsCurrentAddons(t *testing.T) {
	status := agent.StatusAnswer{Kind: "worker", NodeReady: "True"}
	addons := map[string]any{"addons": true}
	left := serveAgent(t, map[string]any{"GET /status": status,
		"GET /addons-to-restart": []string{"kube-system/Deployment/coredns", "kube-system/Pod/metrics-7c9f5d-x2lq"}})
	if r := runWith(t, left, "components-current", addons); r.GetResult() != hookv1.RunResponse_RESULT_RETRY ||
		r.GetMessage() != "the add-ons' restart with the current Kubernetes CAs is not over: kube-system/Deployment/coredns, kube-system/Pod/metrics-7c9f5d-x2lq" {
		t.Errorf("components-current with an add-on to restart: %v", r)
	}
	if r := run(t, left, "components-current"); !ok(r) {
		t.Errorf("components-current without addons: %v", r)
	}
	none := serveAgent(t, map[string]any{"GET /status": status, "GET /addons-to-restart": []string{}})
	if r := runWith(t, none, "components-current", addons); !ok(r) {
		t.Errorf("components-current after the restart: %v", r)
	}
}
