package agent

import (
	"context"
	"testing"
)

// EtcdState lists the members with their health and the leader. MoveLeader moves the leadership
// away from the given member, and does nothing if another one leads.
func TestEtcdStateAndMoveLeader(t *testing.T) {
	t.Parallel()
	s, _, _ := memberNode(t, "cp2")
	a := agentOf(s)
	ctx := context.Background()
	st, err := a.EtcdState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	leader := ""
	for _, m := range st.Members {
		if m.Unhealthy != "" || m.Learner {
			t.Errorf("member %+v, want a healthy voter", m)
		}
		if m.Leader {
			leader = m.Name
		}
	}
	if len(st.Members) != 2 || leader == "" || len(st.ClusterID) != 16 {
		t.Fatalf("state %+v", st)
	}
	other := map[string]string{"n1": "cp2", "cp2": "n1"}[leader]
	if got, err := a.MoveLeader(ctx, other, ""); err != nil || got != leader {
		t.Errorf("moving the leadership away from %s, which does not lead: %q, %v", other, got, err)
	}
	if got, err := a.MoveLeader(ctx, leader, other); err != nil || got != other {
		t.Errorf("moving the leadership away from %s: %q, %v; want %s", leader, got, err, other)
	}
}
