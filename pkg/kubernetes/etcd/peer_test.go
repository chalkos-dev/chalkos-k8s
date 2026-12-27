package etcd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd/etcdtest"
)

// A member that was started without a quorum lists its cluster's members at its peer port, although
// it answers no client.
func TestPeerMembers(t *testing.T) {
	t.Parallel()
	ca := etcdtest.NewCA(t)
	m := etcdtest.StartNew(t, ca, "cp1")
	cli := dial(t, ca, m)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// A voter that never starts takes the quorum.
	lost := etcdtest.UnusedURL(t)
	added, err := cli.MemberAdd(ctx, []string{lost})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(false); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if list, err := cli.Members(rctx); err == nil {
		t.Fatalf("etcd without a quorum lists its members to a client: %v", list)
	}

	clusterID, list, err := PeerMembers(ctx, m.PeerURL, etcdtest.ClientTLS(t, ca))
	if err != nil {
		t.Fatal(err)
	}
	if clusterID != added.Header.ClusterId {
		t.Errorf("cluster %x, want %x", clusterID, added.Header.ClusterId)
	}
	slices.SortFunc(list, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	if len(list) != 2 {
		t.Fatalf("members %+v, want cp1 and the voter that never started", list)
	}
	if voter := list[0]; voter.ID != added.Member.ID || voter.Name != "" || !slices.Equal(voter.PeerURLs, []string{lost}) || len(voter.ClientURLs) != 0 || voter.Learner {
		t.Errorf("the voter that never started: %+v", voter)
	}
	if self := list[1]; self.ID != added.Header.MemberId || self.Name != "cp1" || !slices.Equal(self.PeerURLs, []string{m.PeerURL}) || !slices.Equal(self.ClientURLs, []string{m.ClientURL}) || self.Learner {
		t.Errorf("cp1: %+v", self)
	}
}

// PeerMembers reads a learner as one. An answer that is not etcd's is an error and never an empty
// list, which would look like a cluster without other members.
func TestPeerMembersAnswers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status        int
		clusterID     string
		body          string
		want, problem string
	}{
		"a learner":            {status: http.StatusOK, clusterID: "8f3a1c62d0e94b17", body: `[{"id": 18302628885633695743, "name": "cp1", "peerURLs": ["https://192.168.100.11:2380"], "isLearner": true}]`, want: "cp1"},
		"an error":             {status: http.StatusServiceUnavailable, clusterID: "8f3a1c62d0e94b17", body: "[]", problem: "503"},
		"without a cluster ID": {status: http.StatusOK, body: "[]", problem: "the cluster's ID"},
		"no list":              {status: http.StatusOK, clusterID: "8f3a1c62d0e94b17", body: "<html>", problem: "read the members"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/members" {
				t.Errorf("%s: asked for %s", name, r.URL.Path)
			}
			if tc.clusterID != "" {
				w.Header().Set("X-Etcd-Cluster-ID", tc.clusterID)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		clusterID, list, err := PeerMembers(context.Background(), srv.URL, nil)
		srv.Close()
		if tc.problem != "" {
			if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Errorf("%s: %v, %v, want an error with %q", name, list, err, tc.problem)
			}
			continue
		}
		if err != nil || clusterID != 0x8f3a1c62d0e94b17 || len(list) != 1 || list[0].Name != tc.want || list[0].ID != 18302628885633695743 || !list[0].Learner {
			t.Errorf("%s: %x, %+v, %v", name, clusterID, list, err)
		}
	}
}
