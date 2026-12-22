package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/connrotation"

	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// credentialValidity is the lifetime of chalkd's client certificates for the API server and etcd.
// These certificates allow everything, so they are short-lived and exist only in memory.
const credentialValidity = time.Hour

// credential issues one of chalkd's client certificates from a CA of the materials when a
// connection needs it, and a new one once half its lifetime has passed.
type credential struct {
	// issue issues the certificate. ca holds the PEM certificates of the CAs that the server's
	// certificate may chain to, including the CA that issues the credential.
	issue func(now time.Time) (pki.CertKey, error)
	ca    string
	now   func() time.Time
	// conns are the connections to the API server. A connection keeps the certificate it was made
	// with, so they are closed when the certificate is replaced.
	conns *connrotation.ConnectionTracker

	mu      sync.Mutex
	cert    *tls.Certificate
	renewAt time.Time
	// issued counts the certificates issued. closed is the value of issued when the connections
	// were last closed.
	issued, closed int
}

// newCredential returns the credential for the API server, in system:masters.
func newCredential(share kpki.Secrets, now func() time.Time) *credential {
	return issuing(kpki.IssueChalkd, share, share.CABundle(), now)
}

// newEtcdCredential returns the credential for etcd.
func newEtcdCredential(share kpki.Secrets, now func() time.Time) (*credential, error) {
	if share.EtcdCA == nil {
		return nil, errors.New("the node's share holds no etcd CA")
	}
	return issuing(kpki.IssueEtcdClient, share, share.EtcdCABundle(), now), nil
}

// issuing returns a credential whose certificates come from issue and are valid for
// credentialValidity. It is for a server whose certificate chains to the CAs in ca.
func issuing(issue func(kpki.Secrets, time.Duration, time.Time) (pki.CertKey, error), share kpki.Secrets, ca string, now func() time.Time) *credential {
	return &credential{
		issue: func(now time.Time) (pki.CertKey, error) { return issue(share, credentialValidity, now) },
		ca:    ca, now: now, conns: connrotation.NewConnectionTracker(),
	}
}

// GetClientCertificate returns the current certificate, issuing one when there is none or
// half its lifetime has passed.
func (c *credential) GetClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cert != nil && now.Before(c.renewAt) {
		return c.cert, nil
	}
	ck, err := c.issue(now)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair([]byte(ck.Certificate), []byte(ck.Key))
	if err != nil {
		return nil, err
	}
	if cert.Leaf == nil {
		if cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, err
		}
	}
	c.cert = &cert
	c.renewAt = now.Add(cert.Leaf.NotAfter.Sub(now) / 2)
	c.issued++
	return c.cert, nil
}

// rotated reports whether the certificate was replaced since the connections were last closed. It
// reports each replacement once.
func (c *credential) rotated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.issued <= 1 || c.issued == c.closed {
		return false
	}
	c.closed = c.issued
	return true
}

// renew replaces the certificate at its half-life until ctx ends. It then closes the older
// connections, so no connection outlives the certificate it authenticated with.
func (c *credential) renew(ctx context.Context) {
	for {
		c.mu.Lock()
		wait := c.renewAt.Sub(c.now())
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if _, err := c.GetClientCertificate(nil); err != nil {
			log.Printf("kubernetes: issue chalkd's client certificate: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			continue
		}
		if c.rotated() {
			c.conns.CloseAll()
		}
	}
}

// tlsConfig returns a TLS configuration that trusts the CA and authenticates with the credential.
func (c *credential) tlsConfig() (*tls.Config, error) {
	roots, err := pki.BundlePool(c.ca)
	if err != nil {
		return nil, fmt.Errorf("the share's CA: %w", err)
	}
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, GetClientCertificate: c.GetClientCertificate}, nil
}

// restConfig returns the configuration for reaching the API server at the URL server with the
// credential.
func (c *credential) restConfig(server string) (*rest.Config, error) {
	transport, err := c.transport()
	if err != nil {
		return nil, err
	}
	return &rest.Config{Host: server, Transport: transport, Timeout: 30 * time.Second}, nil
}

// transport returns a transport that authenticates with the credential and whose connections renew
// can close.
func (c *credential) transport() (*http.Transport, error) {
	tlsConfig, err := c.tlsConfig()
	if err != nil {
		return nil, err
	}
	dialer := connrotation.NewDialerWithTracker((&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext, c.conns)
	return &http.Transport{
		DialContext:         dialer.DialContext,
		TLSClientConfig:     tlsConfig,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	}, nil
}

// due reports whether the certificate has reached its half-life or none was issued yet.
func (c *credential) due() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cert == nil || !c.now().Before(c.renewAt)
}
