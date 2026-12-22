package rollout

import (
	"testing"
	"time"

	hookv1 "github.com/chalkos-dev/chalkos/pkg/api/hook/v1"
)

// voters returns healthy voters with the given names. cp1 is the leader.
func voters(names ...string) []Member {
	var out []Member
	for i, n := range names {
		out = append(out, Member{ID: string(rune('a' + i)), Name: n, Leader: i == 0})
	}
	return out
}

// TestQuorum proves that a voter may reboot only if enough other voters are healthy. With fewer
// than three voters the gate passes, because the descriptor's disruption gate decides then.
func TestQuorum(t *testing.T) {
	down := func(m []Member, names ...string) []Member {
		for i := range m {
			for _, n := range names {
				if m[i].Name == n {
					m[i].Unhealthy = "context deadline exceeded"
				}
			}
		}
		return m
	}
	reserved := func(m []Member, name string) []Member {
		for i := range m {
			if m[i].Name == name {
				m[i].Unhealthy = "it holds etcd's restart reservation"
			}
		}
		return m
	}
	learner := voters("cp1", "cp2", "cp3")
	learner[2].Learner = true
	for name, tc := range map[string]struct {
		members []Member
		args    QuorumArgs
		result  hookv1.RunResponse_Result
		after   time.Duration
		message string
	}{
		"three healthy":                {voters("cp1", "cp2", "cp3"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_OK, 0, "without cp1 etcd has 2 healthy voters of 3"},
		"three, one other down":        {down(voters("cp1", "cp2", "cp3"), "cp3"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_RETRY, 5 * time.Second, "without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs; cp3: context deadline exceeded"},
		"three, one other reserved":    {reserved(voters("cp1", "cp2", "cp3"), "cp2"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_RETRY, 5 * time.Second, "without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs; cp2: it holds etcd's restart reservation"},
		"four healthy":                 {voters("cp1", "cp2", "cp3", "cp4"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_OK, 0, "without cp1 etcd has 3 healthy voters of 4"},
		"four, one other down":         {down(voters("cp1", "cp2", "cp3", "cp4"), "cp4"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_RETRY, 5 * time.Second, "without cp1 etcd has 2 healthy voters of 4, fewer than the 3 its quorum needs"},
		"the rebooting one down":       {down(voters("cp1", "cp2", "cp3"), "cp1"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_OK, 0, "without cp1 etcd has 2 healthy voters of 3"},
		"not a member":                 {voters("cp1", "cp2", "cp3"), QuorumArgs{"cp4", true}, hookv1.RunResponse_RESULT_OK, 0, "cp4 is no etcd member"},
		"a learner":                    {learner, QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_RETRY, 10 * time.Second, "etcd member cp3 is a learner yet; it joins first"},
		"one voter, a reboot":          {voters("cp1"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_OK, 0, "etcd has 1 voter, and without cp1 fewer than the 1 its quorum needs"},
		"two voters, a reboot":         {voters("cp1", "cp2"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_OK, 0, "etcd has 2 voters, and without cp1 fewer than the 2 its quorum needs"},
		"two voters, a restart":        {voters("cp1", "cp2"), QuorumArgs{"cp1", false}, hookv1.RunResponse_RESULT_OK, 0, "etcd has 2 voters; the API server of cp1 restarts"},
		"a learner that never started": {append(voters("cp1", "cp2"), Member{ID: "ff", Learner: true}), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_RETRY, 10 * time.Second, "etcd member ff (not started) is a learner yet"},
	} {
		t.Run(name, func(t *testing.T) {
			resp := answer(t, Quorum(tc.members, "", tc.args))
			if resp.Result != tc.result || resp.GetRetryAfter().AsDuration() != tc.after || !contains(resp.Message, tc.message) {
				t.Errorf("Quorum = %s after %v %q, want %s after %v %q", resp.Result, resp.GetRetryAfter().AsDuration(), resp.Message, tc.result, tc.after, tc.message)
			}
		})
	}
	// The restart reservation cannot be read. A member that restarts for a certificate renewal may
	// then still count as healthy, so the gate waits.
	resp := answer(t, Quorum(voters("cp1", "cp2", "cp3"), "etcdserver: request timed out", QuorumArgs{"cp1", true}))
	if resp.Result != hookv1.RunResponse_RESULT_RETRY || resp.GetRetryAfter().AsDuration() != 5*time.Second || resp.Message != "cannot read etcd's restart reservation: etcdserver: request timed out" {
		t.Errorf("Quorum with an unreadable reservation = %s after %v %q", resp.Result, resp.GetRetryAfter().AsDuration(), resp.Message)
	}
}
