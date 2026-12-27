package etcd

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

// peerMember is a member as a peer port lists it at /members.
type peerMember struct {
	ID         uint64   `json:"id"`
	Name       string   `json:"name"`
	PeerURLs   []string `json:"peerURLs"`
	ClientURLs []string `json:"clientURLs"`
	Learner    bool     `json:"isLearner"`
}

// PeerMembers asks the member at the peer URL for its cluster's ID and members. The member answers
// from its own data, so it does so without a quorum too. A member that was restarted without one
// serves no client requests at all, and this is the only way to ask it.
func PeerMembers(ctx context.Context, peerURL string, tlsConfig *tls.Config) (clusterID uint64, members []Member, err error) {
	transport := &http.Transport{TLSClientConfig: tlsConfig, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peerURL+"/members", nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("ask etcd's peer port for the members: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, nil, fmt.Errorf("ask etcd's peer port for the members: %s", resp.Status)
	}
	if clusterID, err = strconv.ParseUint(resp.Header.Get("X-Etcd-Cluster-ID"), 16, 64); err != nil {
		return 0, nil, fmt.Errorf("the cluster's ID at etcd's peer port: %w", err)
	}
	var list []peerMember
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return 0, nil, fmt.Errorf("read the members from etcd's peer port: %w", err)
	}
	for _, m := range list {
		members = append(members, Member(m))
	}
	return clusterID, members, nil
}
