package agent

import (
	"fmt"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// apiConn is chalkd's client for the node's own API server, with its own credential. It is kept
// until the credential reaches its half-life, or the materials or the API server's address change.
type apiConn struct {
	key       string
	cred      *credential
	transport interface{ CloseIdleConnections() }
	client    kubernetes.Interface
}

// apiKey identifies what a client was built from: the materials' Kubernetes CA, the CAs the API
// server's certificate may chain to, and the API server's address.
func apiKey(c k8s.Cluster, share kpki.Secrets) string {
	return share.CA.Certificate + "\x00" + share.CABundle() + "\x00" + c.LocalAPIServer()
}

// apiClient checks the node with need, such as k.etcdMember. It returns a client for the node's own
// API server and what need read. Errors of need are returned unchanged, so a Refusal keeps its
// reason.
func (k *side) apiClient(need func() (controlPlaneNode, error)) (kubernetes.Interface, controlPlaneNode, error) {
	cp, err := need()
	if err != nil {
		return nil, controlPlaneNode{}, err
	}
	client, err := k.hooks.APIClient(cp.cluster, cp.share)
	if err != nil {
		return nil, controlPlaneNode{}, fmt.Errorf("reach the API server: %w", err)
	}
	return client, cp, nil
}

// ownAPIClient returns chalkd's apiConn, whose credential is in system:masters, and replaces it
// when due. On a replacement the old client's idle connections close. Its requests in flight
// finish, as their certificate is still valid. All requests share one client, because a client per
// request would issue a certificate and open a connection each time.
func (k *side) ownAPIClient(c k8s.Cluster, share kpki.Secrets) (kubernetes.Interface, error) {
	key := apiKey(c, share)
	k.apiMu.Lock()
	defer k.apiMu.Unlock()
	if k.api != nil && k.api.key == key && !k.api.cred.due() {
		return k.api.client, nil
	}
	cred := newCredential(share, time.Now)
	if _, err := cred.GetClientCertificate(nil); err != nil {
		return nil, err
	}
	transport, err := cred.transport()
	if err != nil {
		return nil, err
	}
	// The timeout is a minute because rewriting every encrypted object takes longer than one
	// ordinary request.
	client, err := kubernetes.NewForConfig(&rest.Config{Host: c.LocalAPIServer(), Transport: transport, Timeout: time.Minute})
	if err != nil {
		return nil, err
	}
	if k.api != nil {
		k.api.transport.CloseIdleConnections()
	}
	k.api = &apiConn{key: key, cred: cred, transport: transport, client: client}
	return client, nil
}
