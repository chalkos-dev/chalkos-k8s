package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// kubelet stands in for the kubelet's health endpoint, healthy or not.
func kubelet(t *testing.T, healthy *bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !*healthy {
			http.Error(w, "not healthy", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/healthz"
}

// checkHealth checks the agent's health. decided is whether the agent should decide at all. An
// empty want means healthy, otherwise the error must contain want.
func checkHealth(t *testing.T, n *testNode, decided bool, want string) {
	t.Helper()
	got, err := (&Agent{k: n.k}).Health(context.Background())
	switch {
	case got != decided:
		t.Errorf("decided %v, want %v (err %v)", got, decided, err)
	case want == "" && err != nil:
		t.Errorf("not healthy: %v", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("health = %v, want %q", err, want)
	}
}

func TestHealthOfAWorker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		share   bool
		kubelet bool
		node    error
		decided bool
		want    string
	}{
		{"healthy", true, true, nil, true, ""},
		{"kubelet not healthy", true, false, nil, true, "the kubelet is not healthy"},
		{"Node not registered", true, true, errors.New("nodes \"n1\" not found"), true, "the Node is not registered"},
		// A worker without a share belongs to no cluster yet.
		{"no share", false, false, errors.New("no kubeconfig"), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := kubernetesNode(t, k8s.KindWorker, tc.share)
			s.k.hooks.Node = func(context.Context) (*corev1.Node, error) { return kubernetestest.ReadyNode(), tc.node }
			healthy := tc.kubelet
			s.k.o.Kubelet = kubelet(t, &healthy)
			checkHealth(t, s, tc.decided, tc.want)
		})
	}
	s := kubernetesNode(t, k8s.KindWorker, true)
	kubernetestest.WithoutAddress(t, s.k.state.Paths, "no ipv4 node address matches validSubnets 10.0.0.0/8")
	healthy := true
	s.k.o.Kubelet = kubelet(t, &healthy)
	checkHealth(t, s, true, "preparation failed: no ipv4 node address")
}

func TestHealthOfAControlPlane(t *testing.T) {
	s, _, members := memberNode(t)
	k := s.k
	ready, healthy := true, true
	k.hooks.APIServerReady = func(context.Context, k8s.Cluster, kpki.Secrets) bool { return ready }
	k.o.Kubelet = kubelet(t, &healthy)
	checkHealth(t, s, true, "")
	ready = false
	checkHealth(t, s, true, "the API server is not ready")
	ready, healthy = true, false
	checkHealth(t, s, true, "the kubelet is not healthy")
	healthy = true
	k.timing.EtcdTimeout = 2 * time.Second
	members["n1"].Stop()
	checkHealth(t, s, true, "the etcd member is not healthy")

	// A control plane waiting for its bootstrap leaves the decision to the other checks.
	s2 := kubernetesNode(t, k8s.KindControlPlane, true)
	if m, _, _ := s2.k.state.ReadMembership(); m == knode.MembershipBootstrapped {
		t.Fatal("bootstrapped")
	}
	s2.k.o.Kubelet = "http://127.0.0.1:1/healthz"
	checkHealth(t, s2, false, "")
}

// TestHealthWithoutACluster checks that the agent leaves the decision to the boot's other checks on
// a node whose config gives no cluster. Such a node may hold materials: the image gives a worker's
// to every node that is not a control plane.
func TestHealthWithoutACluster(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		share bool
	}{
		{"worker without materials", k8s.KindWorker, false},
		{"worker with materials", k8s.KindWorker, true},
		{"control plane without materials", k8s.KindControlPlane, false},
		{"control plane with materials", k8s.KindControlPlane, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := kubernetesNode(t, tc.kind, tc.share)
			if err := os.Remove(s.k.state.Cluster); err != nil {
				t.Fatal(err)
			}
			// No kubelet answers on a node without a cluster.
			s.k.o.Kubelet = "http://127.0.0.1:1/healthz"
			checkHealth(t, s, false, "")
		})
	}
}
