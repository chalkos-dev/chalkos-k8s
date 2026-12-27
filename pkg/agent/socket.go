package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
)

// Socket is where the agent answers the flavor's hooks.
const Socket = "/run/k8s/agent.sock"

// Busy says why a delivery should wait, or returns "" when it need not. A delivery that restarts
// the agent while the join adds and promotes the node's etcd member would leave a learner behind. A
// join that still waits for the cluster does not hold up a delivery, because it may be waiting for
// exactly that delivery.
//
// A recovery of etcd holds up a delivery too, because a restart of the agent or the node would end
// it.
func (a *Agent) Busy() string {
	k := a.k
	k.mu.Lock()
	step := k.recoveryStepLocked()
	k.mu.Unlock()
	if step != "" {
		return "the node is recovering etcd: " + step
	}
	if m, _, err := k.state.ReadMembership(); err != nil || m != knode.MembershipJoining {
		return ""
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.joining && !k.joinWaiting {
		return "the node is joining the cluster's etcd: " + k.joinStep
	}
	return ""
}

// busyAnswer is the answer to GET /busy.
type busyAnswer struct {
	Busy string `json:"busy"`
}

// HealthAnswer is the answer to GET /health: whether the agent decided the node's health and, if it
// did, why the node is not healthy. The reason is empty for a healthy node.
type HealthAnswer struct {
	Decided bool   `json:"decided"`
	Problem string `json:"problem,omitempty"`
}

// BootstrapAnswer is the answer to POST /bootstrap: how many objects the control plane applied,
// whether the node was bootstrapped already, and the ID of its etcd cluster.
type BootstrapAnswer struct {
	Applied   int    `json:"applied"`
	Already   bool   `json:"already"`
	ClusterID string `json:"clusterId"`
}

// errorAnswer is the answer of an endpoint that failed: the error, and the reason if it was a
// refusal.
type errorAnswer struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

// StatusAnswer is the answer to GET /status: the node's Kubernetes status. On a control plane that
// is or becomes an etcd member, it also has the part in etcd that the member reports, or why the
// member could not be asked.
type StatusAnswer struct {
	Status
	Etcd      *EtcdFact `json:"etcd,omitempty"`
	EtcdError string    `json:"etcdError,omitempty"`
	// Retired are the names that a bootstrapped control plane's admission policy refuses.
	// RetiredError is why they could not be read.
	Retired      *RetiredNames `json:"retired,omitempty"`
	RetiredError string        `json:"retiredError,omitempty"`
	// WrongSources are the other members' addresses that a control plane reaches from a source
	// address missing in its certificates. etcd refuses such connections.
	WrongSources []WrongSource `json:"wrongSources,omitempty"`
}

// RetireRequest is the body of POST /retire: the name to retire.
type RetireRequest struct {
	Node string `json:"node"`
}

// Reencrypted is the answer to POST /reencrypt: how many objects it rewrote, and how many etcd then
// has under each key.
type Reencrypted struct {
	Rewritten uint64    `json:"rewritten"`
	Encrypted Encrypted `json:"encrypted"`
}

// LeaveRequest is the body of POST /etcd/leave; see EtcdLeave.
type LeaveRequest struct {
	ThroughOthers bool   `json:"throughOthers"`
	Leader        string `json:"leader"`
}

// RemoveMemberRequest is the body of POST /etcd/remove-member; see EtcdRemoveMember.
type RemoveMemberRequest struct {
	Member       string `json:"member"`
	IgnoreQuorum bool   `json:"ignoreQuorum"`
	Leader       string `json:"leader"`
}

// Report returns the node's current Kubernetes status. On a control plane that is or becomes an
// etcd member, it includes the part in etcd and the other members that it reaches from an address
// etcd refuses.
func (a *Agent) Report(ctx context.Context) (StatusAnswer, error) {
	k := a.k
	st, err := k.status(ctx)
	if err != nil {
		return StatusAnswer{}, err
	}
	s := StatusAnswer{Status: *st}
	if st.Kind == k8s.KindControlPlane && (st.Phase == PhaseBootstrapped || st.Phase == PhaseJoining) {
		e, members, err := k.etcdMembers(ctx)
		if err != nil {
			s.EtcdError = err.Error()
		} else {
			s.Etcd = &e
		}
		s.WrongSources = k.wrongSources(members, st.Phase == PhaseJoining)
	}
	if st.Kind == k8s.KindControlPlane && st.Phase == PhaseBootstrapped {
		if r, err := k.retiredNames(ctx); err != nil {
			s.RetiredError = err.Error()
		} else {
			s.Retired = &r
		}
	}
	return s, nil
}

// bootstrap bootstraps the node, or reports that it is already a member. In both cases it returns
// the etcd cluster's ID.
func (a *Agent) bootstrap(ctx context.Context) (BootstrapAnswer, error) {
	applied, err := a.Bootstrap(ctx)
	var b BootstrapAnswer
	switch {
	case errors.Is(err, ErrBootstrappedAlready):
		b.Already = true
	case err != nil:
		return BootstrapAnswer{}, err
	}
	b.Applied = applied
	e, err := a.k.etcdFact(ctx)
	if err != nil {
		return BootstrapAnswer{}, fmt.Errorf("the bootstrapped node's etcd: %w", err)
	}
	b.ClusterID = e.ClusterID
	return b, nil
}

// Serve answers the hooks on the Unix socket path until ctx ends. Only root can read the socket,
// and the hooks run as root. The endpoints are:
//
//   - GET /busy: why a delivery should wait
//   - GET /facts: the node's facts
//   - GET /health: the node's health
//   - GET /status: the node's status
//   - GET /etcd/members: the members of its etcd cluster
//   - GET /etcd/state: the members' health and the leader
//   - GET /api-servers: the API servers and Nodes
//   - POST /bootstrap: bootstrap the node
//   - POST /etcd/leave: take the node out of etcd
//   - POST /etcd/remove-member: remove another member
//   - POST /etcd/recover: make the node etcd's only member after the others were lost
//   - POST /etcd/move-leader: hand off etcd's leadership
//   - POST /etcd/restart/reserve, POST /etcd/restart/release: etcd's restart reservation for a
//     reboot
//   - GET /etcd/restart, POST /etcd/restart/unlock: read and delete that reservation as an
//     operator
//   - POST /drain, POST /uncordon: drain and uncordon a Node
//   - POST /retire: the Kubernetes part of retiring a name
//   - POST /restart-addons, GET /addons-to-restart, GET /token-secrets, GET /encrypted, POST /reencrypt,
//     POST /renew-kubelet-serving: the steps of rotations
//   - GET /pods-trust-ca, GET /tokens: what the end of a rotation waits for. The query parameters
//     accepted of /pods-trust-ca and switched of /tokens are the times when every node had applied
//     the accept and the switch, in RFC 3339.
func (a *Agent) Serve(ctx context.Context, path string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /busy", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, busyAnswer{Busy: a.Busy()}, nil)
	})
	mux.HandleFunc("GET /facts", func(w http.ResponseWriter, r *http.Request) {
		f, err := a.Facts(r.Context())
		answer(w, f, err)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		decided, err := a.Health(r.Context())
		h := HealthAnswer{Decided: decided}
		if err != nil {
			h.Problem = err.Error()
		}
		answer(w, h, nil)
	})
	mux.HandleFunc("POST /bootstrap", func(w http.ResponseWriter, r *http.Request) {
		b, err := a.bootstrap(r.Context())
		answer(w, b, err)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		s, err := a.Report(r.Context())
		answer(w, s, err)
	})
	mux.HandleFunc("GET /etcd/state", func(w http.ResponseWriter, r *http.Request) {
		st, err := a.EtcdState(r.Context())
		answer(w, st, err)
	})
	mux.HandleFunc("GET /api-servers", func(w http.ResponseWriter, r *http.Request) {
		f, err := a.APIServers(r.Context())
		answer(w, f, err)
	})
	mux.HandleFunc("POST /etcd/move-leader", func(w http.ResponseWriter, r *http.Request) {
		var req rollout.MoveLeaderArgs
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		leader, err := a.MoveLeader(r.Context(), req.Away, req.Leader)
		answer(w, rollout.Moved{Leader: leader}, err)
	})
	mux.HandleFunc("POST /etcd/restart/reserve", func(w http.ResponseWriter, r *http.Request) {
		var req RestartArgs
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		res, err := a.ReserveRestart(r.Context(), req.Node)
		answer(w, res, err)
	})
	mux.HandleFunc("POST /etcd/restart/release", func(w http.ResponseWriter, r *http.Request) {
		var req RestartArgs
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		released, err := a.ReleaseRestart(r.Context(), req.Node)
		answer(w, RestartReleased{Released: released}, err)
	})
	mux.HandleFunc("GET /etcd/restart", func(w http.ResponseWriter, r *http.Request) {
		l, err := a.RestartLock(r.Context())
		answer(w, l, err)
	})
	mux.HandleFunc("POST /etcd/restart/unlock", func(w http.ResponseWriter, r *http.Request) {
		var req RestartUnlockArgs
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		res, err := a.RestartUnlock(r.Context(), req)
		answer(w, res, err)
	})
	mux.HandleFunc("POST /retire", func(w http.ResponseWriter, r *http.Request) {
		var req RetireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		ret, err := a.Retire(r.Context(), req.Node)
		answer(w, ret, err)
	})
	mux.HandleFunc("POST /restart-addons", func(w http.ResponseWriter, r *http.Request) {
		res, err := a.RestartAddons(r.Context())
		answer(w, res, err)
	})
	mux.HandleFunc("GET /addons-to-restart", func(w http.ResponseWriter, r *http.Request) {
		names, err := a.AddonsToRestart(r.Context())
		answer(w, names, err)
	})
	mux.HandleFunc("GET /token-secrets", func(w http.ResponseWriter, r *http.Request) {
		names, err := a.TokenSecrets(r.Context())
		answer(w, names, err)
	})
	mux.HandleFunc("GET /pods-trust-ca", func(w http.ResponseWriter, r *http.Request) {
		accepted, err := time.Parse(time.RFC3339, r.URL.Query().Get("accepted"))
		if err != nil {
			answer(w, nil, fmt.Errorf("accepted: %w", err))
			return
		}
		p, err := a.PodsTrustCA(r.Context(), accepted)
		answer(w, p, err)
	})
	mux.HandleFunc("GET /tokens", func(w http.ResponseWriter, r *http.Request) {
		switched, err := time.Parse(time.RFC3339, r.URL.Query().Get("switched"))
		if err != nil {
			answer(w, nil, fmt.Errorf("switched: %w", err))
			return
		}
		t, err := a.Tokens(r.Context(), switched, time.Now())
		answer(w, t, err)
	})
	mux.HandleFunc("GET /encrypted", func(w http.ResponseWriter, r *http.Request) {
		e, err := a.Encrypted(r.Context())
		answer(w, e, err)
	})
	mux.HandleFunc("POST /reencrypt", func(w http.ResponseWriter, r *http.Request) {
		rewritten, e, err := a.Reencrypt(r.Context())
		answer(w, Reencrypted{Rewritten: rewritten, Encrypted: e}, err)
	})
	mux.HandleFunc("POST /renew-kubelet-serving", func(w http.ResponseWriter, r *http.Request) {
		answer(w, struct{}{}, a.RenewKubeletServing(r.Context()))
	})
	mux.HandleFunc("POST /drain", func(w http.ResponseWriter, r *http.Request) {
		var req rollout.DrainArgs
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		d, err := a.Drain(r.Context(), req)
		answer(w, d, err)
	})
	mux.HandleFunc("POST /uncordon", func(w http.ResponseWriter, r *http.Request) {
		var req rollout.NodeArgs
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		uncordoned, err := a.Uncordon(r.Context(), req.Node)
		answer(w, rollout.Uncordoned{Uncordoned: uncordoned}, err)
	})
	mux.HandleFunc("GET /etcd/members", func(w http.ResponseWriter, r *http.Request) {
		m, err := a.EtcdMembers(r.Context())
		answer(w, m, err)
	})
	mux.HandleFunc("POST /etcd/leave", func(w http.ResponseWriter, r *http.Request) {
		var req LeaveRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		answer(w, struct{}{}, a.EtcdLeave(r.Context(), req.ThroughOthers, req.Leader))
	})
	mux.HandleFunc("POST /etcd/remove-member", func(w http.ResponseWriter, r *http.Request) {
		var req RemoveMemberRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		m, err := a.EtcdRemoveMember(r.Context(), req.Member, req.IgnoreQuorum, req.Leader)
		answer(w, m, err)
	})
	mux.HandleFunc("POST /etcd/recover", func(w http.ResponseWriter, r *http.Request) {
		var req RecoverRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, nil, err)
			return
		}
		res, err := a.EtcdRecover(r.Context(), req.Lost)
		answer(w, res, err)
	})
	return serve(ctx, path, mux)
}

// VIPSocket is where chalkos-k8s vip answers the hooks vip-release and vip-resume, and the agent
// before the node leaves etcd.
const VIPSocket = "/run/k8s/vip.sock"

// ServeVIP answers the hooks and the agent on the Unix socket path of chalkos-k8s vip until ctx
// ends. POST /vip/release makes the node stand down from the VIP election, and POST /vip/resume
// ends that. Only root can read the socket, and the hooks run as root.
func (a *Agent) ServeVIP(ctx context.Context, path string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /vip/release", func(w http.ResponseWriter, r *http.Request) {
		rel, err := a.ReleaseVIP(r.Context())
		answer(w, rel, err)
	})
	mux.HandleFunc("POST /vip/resume", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, a.ResumeVIP(), nil)
	})
	return serve(ctx, path, mux)
}

// serve answers with mux on the Unix socket path until ctx ends. Only root can read the socket.
func serve(ctx context.Context, path string, mux *http.ServeMux) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// answer writes v as JSON. A refusal gets status 409 and any other error status 500.
func answer(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if r, ok := errors.AsType[*Refusal](err); ok {
		w.WriteHeader(http.StatusConflict)
		v = errorAnswer{Error: r.Message, Reason: r.Reason}
	} else if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		v = errorAnswer{Error: err.Error()}
	}
	_ = json.NewEncoder(w).Encode(v)
}

// Ask calls an endpoint, such as GET /facts, of the agent at the socket path. It sends in as the
// JSON body unless it is nil, and decodes the answer into out. If the endpoint failed, the error
// has the agent's message; a refusal is a *Refusal.
func Ask(ctx context.Context, path, method, endpoint string, in, out any) error {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+endpoint, body)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e errorAnswer
		switch err := json.NewDecoder(resp.Body).Decode(&e); {
		case err != nil || e.Error == "":
			return fmt.Errorf("the agent answers %s", resp.Status)
		case e.Reason != "":
			return &Refusal{Reason: e.Reason, Message: e.Error}
		}
		return errors.New(e.Error)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// AskBusy asks the agent at the socket path why a delivery should wait. It returns "" when it need
// not.
func AskBusy(ctx context.Context, path string) (string, error) {
	var b busyAnswer
	err := Ask(ctx, path, http.MethodGet, "/busy", nil, &b)
	return b.Busy, err
}
