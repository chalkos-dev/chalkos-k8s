package hooks

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"

	hookv1 "github.com/chalkos-dev/chalkos/pkg/api/hook/v1"
	"github.com/chalkos-dev/chalkos/pkg/hook"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
)

// kubeletCert returns a PEM certificate for the kubelet of node.
func kubeletCert(t *testing.T, node string) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "system:node:" + node, Organization: []string{"system:nodes"}},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// config returns a delivered config with a Node document of the type nodeType.
func config(nodeType string) *hook.DeliveryConfig {
	return &hook.DeliveryConfig{Documents: []map[string]any{{
		"apiVersion": "k8s.chalkos.dev/v1alpha1", "kind": "Node", "metadata": map[string]any{"name": "default"},
		"spec": map[string]any{"type": nodeType},
	}}}
}

// serveBusy answers GET /busy on a socket with busy, like the agent, and returns the socket.
func serveBusy(t *testing.T, busy string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"busy": busy})
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return path
}

// check runs check-delivery for d on the node w1, with the agent at socket, the way chalkd runs it.
func check(t *testing.T, socket string, d hook.Delivery) *hookv1.RunResponse {
	t.Helper()
	d.APIVersion = hook.DeliveryAPIVersion
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var args map[string]any
	if err := json.Unmarshal(data, &args); err != nil {
		t.Fatal(err)
	}
	a, err := structpb.NewStruct(args)
	if err != nil {
		t.Fatal(err)
	}
	req, err := protojson.Marshal(&hookv1.ProgramRequest{ApiVersion: hook.APIVersion, Method: hookv1.ProgramRequest_METHOD_RUN, Self: "w1",
		Run: &hookv1.RunRequest{Hook: "check-delivery", Args: a, Attempt: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if status := hook.ServeIO(context.Background(), bytes.NewReader(req), &out, &errOut, New(Options{Socket: socket}).Handlers()...); status != 0 {
		t.Fatalf("check-delivery exited %d: %s", status, errOut.String())
	}
	var resp hookv1.ProgramResponse
	if err := protojson.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.GetRun()
}

// ok reports whether r answers OK, and denied whether it answers DENIED with the reason.
func ok(r *hookv1.RunResponse) bool { return r.GetResult() == hookv1.RunResponse_RESULT_OK }

func denied(r *hookv1.RunResponse, reason string) bool {
	return r.GetResult() == hookv1.RunResponse_RESULT_DENIED && r.GetReason().GetReason() == reason
}

// TestCheckDeliveryMaterials proves that the check refuses materials for another type of node than
// the Node document's, and a worker's kubelet certificate for another node. An install and all
// other deliveries pass.
func TestCheckDeliveryMaterials(t *testing.T) {
	none := filepath.Join(t.TempDir(), "none.sock")
	worker := func(node string) *hook.DeliveryMaterials {
		return &hook.DeliveryMaterials{Cluster: "lab", Items: map[string]hook.DeliveryMaterial{
			"ca":            {Type: "x509-ca"},
			"kubeletClient": {Type: "leaf", WithKey: true, Certificate: kubeletCert(t, node)},
		}}
	}
	controlPlane := &hook.DeliveryMaterials{Cluster: "lab", Items: map[string]hook.DeliveryMaterial{"ca": {Type: "x509-ca", WithKey: true}}}
	for name, tc := range map[string]struct {
		d      hook.Delivery
		reason string
	}{
		"worker's materials":                 {hook.Delivery{Phase: hook.PhaseApply, Config: config("worker"), Materials: worker("w1")}, ""},
		"control plane's materials":          {hook.Delivery{Phase: hook.PhaseApply, Config: config("controlplane"), Materials: controlPlane}, ""},
		"worker's for a control plane":       {hook.Delivery{Phase: hook.PhaseApply, Config: config("controlplane"), Materials: worker("w1")}, ReasonMaterialsKind},
		"control plane's for a worker":       {hook.Delivery{Phase: hook.PhaseApply, Config: config("worker"), Materials: controlPlane}, ReasonMaterialsKind},
		"another node's kubelet certificate": {hook.Delivery{Phase: hook.PhaseApply, Config: config("worker"), Materials: worker("w2")}, ReasonMaterialsNode},
		"materials alone, by the running":    {hook.Delivery{Phase: hook.PhaseApply, Running: config("controlplane"), Materials: worker("w1")}, ReasonMaterialsKind},
		"an install":                         {hook.Delivery{Phase: hook.PhaseInstall, Config: config("controlplane"), Materials: worker("w1")}, ""},
		"config alone":                       {hook.Delivery{Phase: hook.PhaseApply, Config: config("controlplane")}, ""},
	} {
		got := check(t, none, tc.d)
		if tc.reason == "" && !ok(got) || tc.reason != "" && !denied(got, tc.reason) {
			t.Errorf("%s: %v, want reason %q", name, got, tc.reason)
		}
	}
}

// TestCheckDeliveryWaitsForTheAgent proves that the check answers RETRY while the agent reports the
// node as busy, and OK afterwards.
func TestCheckDeliveryWaitsForTheAgent(t *testing.T) {
	d := hook.Delivery{Phase: hook.PhaseApply, Config: config("controlplane")}
	if got := check(t, serveBusy(t, "the node is joining the cluster's etcd: promote the learner"), d); got.GetResult() != hookv1.RunResponse_RESULT_RETRY {
		t.Errorf("busy: %v, want RETRY", got)
	}
	if got := check(t, serveBusy(t, ""), d); !ok(got) {
		t.Errorf("idle: %v, want OK", got)
	}
}

// serveAgent serves the agent's endpoints on a socket and returns the socket. The keys of answers
// are "METHOD path". A value is sent as JSON, except that a *agent.Refusal is sent the way the
// agent refuses, and a func(body) computes the answer from the request's body.
func serveAgent(t *testing.T, answers map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, `{"error": "no such endpoint"}`, http.StatusInternalServerError)
			return
		}
		switch v := a.(type) {
		case *agent.Refusal:
			w.WriteHeader(http.StatusConflict)
		case func(query url.Values) any:
			a = v(r.URL.Query())
		case func(body map[string]any) any:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			a = v(body)
		}
		_ = json.NewEncoder(w).Encode(a)
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return path
}

// run runs the hook name without arguments, with the agent at socket.
func run(t *testing.T, socket, name string) *hookv1.RunResponse {
	t.Helper()
	return runWith(t, socket, name, nil)
}

// runWith runs the hook name with args on the node cp1, with the agent at socket.
func runWith(t *testing.T, socket, name string, args map[string]any) *hookv1.RunResponse {
	t.Helper()
	return runOpts(t, Options{Socket: socket}, name, args)
}

// runOpts runs the hook name with args on the node cp1, with the options o.
func runOpts(t *testing.T, o Options, name string, args map[string]any) *hookv1.RunResponse {
	t.Helper()
	in, err := structpb.NewStruct(args)
	if err != nil {
		t.Fatal(err)
	}
	if args == nil {
		in = nil
	}
	req, err := protojson.Marshal(&hookv1.ProgramRequest{ApiVersion: hook.APIVersion, Method: hookv1.ProgramRequest_METHOD_RUN, Self: "cp1",
		Run: &hookv1.RunRequest{Hook: name, Attempt: 1, Args: in}})
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if status := hook.ServeIO(context.Background(), bytes.NewReader(req), &out, &errOut, New(o).Handlers()...); status != 0 {
		t.Fatalf("%s exited %d: %s", name, status, errOut.String())
	}
	var resp hookv1.ProgramResponse
	if err := protojson.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.GetRun()
}

// TestAgentHooks proves that facts returns the agent's facts, that bootstrap returns the cluster's
// ID even on a node that is already bootstrapped, and that node-health answers OK, or RETRY if the
// agent finds a problem.
func TestAgentHooks(t *testing.T) {
	socket := serveAgent(t, map[string]any{
		"GET /facts":      map[string]any{"kind": "controlplane", "phase": "bootstrapped", "etcd": map[string]any{"voter": true, "clusterId": "8f3a1c62d0e94b17"}},
		"GET /health":     map[string]any{"decided": true, "problem": "the API server is not ready"},
		"POST /bootstrap": map[string]any{"applied": 19, "clusterId": "8f3a1c62d0e94b17"},
		"GET /status":     map[string]any{"kind": "controlplane", "phase": "bootstrapped", "nodeReady": "True", "controlPlanePods": "current", "controlPlanePodsCurrent": true},
	})
	r := run(t, socket, "facts")
	if !ok(r) || r.GetFacts().AsMap()["etcd"].(map[string]any)["clusterId"] != "8f3a1c62d0e94b17" {
		t.Errorf("facts: %v", r)
	}
	r = run(t, socket, "bootstrap")
	if !ok(r) || r.GetFacts().AsMap()["clusterId"] != "8f3a1c62d0e94b17" || r.GetMessage() != "etcd cluster 8f3a1c62d0e94b17; applied 19 objects" {
		t.Errorf("bootstrap: %v", r)
	}
	if r := run(t, socket, "node-health"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "the API server is not ready" {
		t.Errorf("node-health of a node not healthy: %v", r)
	}
	healthy := serveAgent(t, map[string]any{"GET /health": map[string]any{"decided": false}})
	if r := run(t, healthy, "node-health"); !ok(r) {
		t.Errorf("node-health of a node that leaves it to the other checks: %v", r)
	}
	failing := serveAgent(t, map[string]any{})
	if r := run(t, failing, "bootstrap"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != "no such endpoint" {
		t.Errorf("bootstrap the agent refuses: %v", r)
	}
}

// TestBootstrapWaitsForTheControlPlane proves that bootstrap answers RETRY until the Node is Ready
// and the control-plane pods are current and Ready.
func TestBootstrapWaitsForTheControlPlane(t *testing.T) {
	for status, want := range map[string]string{
		`{"nodeReady": "False", "controlPlanePods": "kube-apiserver is not Ready"}`:   "etcd cluster 8f3a1c62d0e94b17; its Node is not Ready yet: False",
		`{"nodeReady": "True", "controlPlanePods": "kube-apiserver is not Ready"}`:    "etcd cluster 8f3a1c62d0e94b17; its control plane is not ready yet: kube-apiserver is not Ready",
		`{"nodeReady": "", "controlPlanePods": "", "controlPlanePodsCurrent": false}`: "etcd cluster 8f3a1c62d0e94b17; its Node is not Ready yet: unregistered",
	} {
		var st map[string]any
		if err := json.Unmarshal([]byte(status), &st); err != nil {
			t.Fatal(err)
		}
		socket := serveAgent(t, map[string]any{
			"POST /bootstrap": map[string]any{"applied": 19, "clusterId": "8f3a1c62d0e94b17"},
			"GET /status":     st,
		})
		if r := run(t, socket, "bootstrap"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY || r.GetMessage() != want {
			t.Errorf("bootstrap with the status %s: %v, want RETRY %q", status, r, want)
		}
	}
}
