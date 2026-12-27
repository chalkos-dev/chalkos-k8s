package main

import (
	"os"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/hook/hooktest"
)

// TestMain turns the test binary into the hook program when the conformance check runs it.
func TestMain(m *testing.M) {
	if os.Getenv("CHALKOS_K8S_HOOKS_PROGRAM") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// TestConform proves that the program follows the hook protocol: its description, its answers, and
// its handling of bad requests and deadlines. No agent listens on the socket, so most hooks answer
// RETRY. The exceptions answer OK: check-delivery lets the delivery go on, status shows a problem,
// and etcd-health and api-servers report this node's member and API server as down.
func TestConform(t *testing.T) {
	hooktest.Conform(t, hooktest.Program{
		Path: os.Args[0],
		Env:  []string{"CHALKOS_K8S_HOOKS_PROGRAM=1"},
		Calls: []hooktest.Call{
			{Hook: "check-delivery", Args: map[string]any{"apiVersion": "delivery.chalkos.dev/v1", "phase": "apply", "dryRun": false,
				"config": nil, "running": nil, "materials": nil, "trust": map[string]any{"cluster": "", "replaced": false, "clusterCA": ""}, "nodeCertificate": false},
				Want: "RESULT_OK"},
			{Hook: "facts", Want: "RESULT_RETRY"},
			{Hook: "node-health", Want: "RESULT_RETRY"},
			{Hook: "bootstrap", Want: "RESULT_RETRY"},
			{Hook: "status", Want: "RESULT_OK"},
			{Hook: "etcd-members", Want: "RESULT_RETRY"},
			{Hook: "etcd-leave", Args: map[string]any{"throughOthers": false, "leader": ""}, Want: "RESULT_RETRY"},
			{Hook: "etcd-remove-member", Args: map[string]any{"member": "cp2", "ignoreQuorum": false, "leader": ""}, Want: "RESULT_RETRY"},
			{Hook: "etcd-recover", Args: map[string]any{"lost": []any{"cp2", "cp3"}}, Want: "RESULT_RETRY"},
			{Hook: "etcd-restart-lock", Want: "RESULT_RETRY"},
			{Hook: "etcd-restart-unlock", Args: map[string]any{"holder": "cp2", "lease": ""}, Want: "RESULT_RETRY"},
			{Hook: "plan", Args: map[string]any{"nodes": map[string]any{}, "flags": map[string]any{"allowDowngrade": false, "deleteEmptyDir": false}}, Want: "RESULT_OK"},
			{Hook: "etcd-quorum", Args: map[string]any{"node": "cp1", "reboot": true}, Want: "RESULT_RETRY"},
			{Hook: "etcd-health", Want: "RESULT_OK"},
			{Hook: "api-servers", Want: "RESULT_OK"},
			{Hook: "node-ready", Want: "RESULT_RETRY"},
			{Hook: "components-current", Want: "RESULT_RETRY"},
			{Hook: "drain", Args: map[string]any{"node": "w1"}, Want: "RESULT_RETRY"},
			{Hook: "uncordon", Args: map[string]any{"node": "w1"}, Want: "RESULT_RETRY"},
			{Hook: "etcd-move-leader", Args: map[string]any{"away": "cp1", "leader": ""}, Want: "RESULT_RETRY"},
			{Hook: "etcd-restart-reserve", Args: map[string]any{"node": "cp1"}, Want: "RESULT_RETRY"},
			{Hook: "etcd-restart-release", Args: map[string]any{"node": "cp1"}, Want: "RESULT_RETRY"},
			{Hook: "revoke", Args: map[string]any{"node": "w1", "retired": true}, Want: "RESULT_RETRY"},
			{Hook: "renew-kubelet-serving", Want: "RESULT_RETRY"},
			{Hook: "restart-addons", Want: "RESULT_RETRY"},
			{Hook: "reencrypt-secrets", Want: "RESULT_RETRY"},
			{Hook: "token-secrets", Want: "RESULT_RETRY"},
			{Hook: "encrypted-current", Want: "RESULT_RETRY"},
			{Hook: "pods-trust-ca", Want: "RESULT_RETRY"},
			{Hook: "tokens-current", Args: map[string]any{"switched": "2026-12-09T10:14:02Z"}, Want: "RESULT_RETRY"},
		},
	})
}
