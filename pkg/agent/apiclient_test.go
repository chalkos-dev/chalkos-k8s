package agent

import (
	"context"
	"testing"
	"time"

	kubernetestest "github.com/chalkos-dev/chalkos-k8s/pkg/agent/agenttest"
	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// apiClientLab is a bootstrapped control plane that reaches its API server with chalkd's own
// client; no API server answers.
func apiClientLab(t *testing.T) *side {
	t.Helper()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	k := s.k
	write(t, k.state.BootstrappedMarker(), "")
	k.hooks.APIClient = k.ownAPIClient
	return k
}

// TestStatusReusesTheAPIClient checks that repeated status reads, which include the static pods,
// use one client and one certificate for the API server. A new share gets a new client.
func TestStatusReusesTheAPIClient(t *testing.T) {
	k := apiClientLab(t)
	status := func() *apiConn {
		t.Helper()
		st, err := k.status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if st.ControlPlanePods == "" {
			t.Fatal("the static pods were read without an API server")
		}
		return k.api
	}
	first := status()
	for range 3 {
		if got := status(); got != first {
			t.Fatal("a status built another client")
		}
	}
	if first.cred.issued != 1 {
		t.Errorf("issued %d certificates, want 1", first.cred.issued)
	}

	kubernetestest.WriteMaterials(t, k.state.Paths, kubernetestest.Materials(t, k8s.KindControlPlane, "n1"))
	if got := status(); got == first || got.cred == first.cred {
		t.Error("a new share reused the client of the one before")
	}
}

// idleCloser records that CloseIdleConnections was called.
type idleCloser struct{ closed int }

func (c *idleCloser) CloseIdleConnections() { c.closed++ }

// TestAPIClientRenewsAtHalfLife checks that a new client with a new certificate is built once the
// certificate reaches its half-life. Only the old client's idle connections are closed, so requests
// in flight can finish.
func TestAPIClientRenewsAtHalfLife(t *testing.T) {
	k := apiClientLab(t)
	if _, _, err := k.apiClient(k.etcdMember); err != nil {
		t.Fatal(err)
	}
	old := k.api
	transport := &idleCloser{}
	old.transport = transport
	if _, _, err := k.apiClient(k.etcdMember); err != nil {
		t.Fatal(err)
	}
	if k.api != old || transport.closed != 0 {
		t.Fatal("a client before its half-life was replaced")
	}
	later := time.Now().Add(credentialValidity / 2)
	old.cred.now = func() time.Time { return later }
	if _, _, err := k.apiClient(k.etcdMember); err != nil {
		t.Fatal(err)
	}
	if k.api == old || k.api.cred == old.cred {
		t.Fatal("the client at its half-life was kept")
	}
	if transport.closed != 1 {
		t.Errorf("closed the old client's idle connections %d times, want 1", transport.closed)
	}
	if old.cred.issued != 1 || old.cred.closed != 0 || k.api.cred.issued != 1 {
		t.Errorf("old credential issued %d and closed its connections at %d, new issued %d; want 1, 0, 1",
			old.cred.issued, old.cred.closed, k.api.cred.issued)
	}
}
