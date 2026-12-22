package e2e

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
	"github.com/chalkos-dev/chalkos/pkg/pki"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/revoked"
)

// renewals renews the node certificates of cp1 and w1 with chalkctl node renew. Afterwards each
// node's chalkd serves a new certificate, and the cluster's Nodes are Ready.
func (c *kubernetesCluster) renewals(t *testing.T) {
	ctx := t.Context()
	for _, name := range []string{"cp1", "w1"} {
		before := c.chalkdSerial(t, name)
		if out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "renew", name); err != nil {
			t.Fatalf("node renew %s: %v\n%s", name, err, out)
		}
		labtest.WaitFor(t, 2*time.Minute, name+"'s chalkd serving its new certificate", func() error {
			if after := c.chalkdSerial(t, name); after == before {
				return fmt.Errorf("%s still serves the certificate %s", name, before)
			}
			return nil
		})
	}
	labtest.WaitFor(t, 3*time.Minute, "cp1 and w1 Ready", func() error { return nodesReady(ctx, c.cs, "cp1", "w1") })
	c.status(t)
}

// chalkdSerial returns the serial number of the certificate that the node's chalkd serves at its
// forwarded port.
func (c *kubernetesCluster) chalkdSerial(t *testing.T, name string) string {
	t.Helper()
	cert := labtest.ClientCertificate(t, pki.RoleReader)
	conn, err := tls.Dial("tcp", c.Nodes[name].Addr, &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{*cert}}) //nolint:gosec // reads the certificate alone
	if err != nil {
		t.Fatalf("%s's chalkd: %v", name, err)
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0].SerialNumber.String()
}

// remove removes w1 with chalkctl node remove. The remove phase drains it through cp1. Its name is
// then retired: the revoke phase adds it to the cluster's admission policy and deletes its Node.
func (c *kubernetesCluster) remove(t *testing.T) {
	out, err := labtest.ChalkctlAt(t, nil, c.file, "node", "remove", "w1")
	if err != nil {
		t.Fatalf("node remove w1: %v\n%s", err, out)
	}
	for _, line := range []string{"drain on cp1: OK", "revoke on cp1: OK \"w1 added to the admission-policy list; its Node deleted\""} {
		if !strings.Contains(out, line) {
			t.Errorf("node remove w1 did not print %q:\n%s", line, out)
		}
	}
}

// revoke checks that the retired w1 stays out of the cluster. The admission policy contains its
// name, its kubelet, which still runs, cannot register its Node again, and cp1's status lists the
// name.
func (c *kubernetesCluster) revoke(t *testing.T) {
	ctx := t.Context()
	p, err := c.cs.AdmissionregistrationV1().ValidatingAdmissionPolicies().Get(ctx, revoked.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Spec.Variables[0].Expression; got != `["w1"]` {
		t.Errorf("the admission policy names %s, want w1", got)
	}
	// The kubelet tries to register its Node every few seconds and must stay refused.
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for wait.Err() == nil {
		switch _, err := c.cs.CoreV1().Nodes().Get(ctx, "w1", metav1.GetOptions{}); {
		case err == nil:
			t.Fatal("w1's kubelet registered its Node again")
		case !apierrors.IsNotFound(err):
			t.Fatal(err)
		}
		select {
		case <-wait.Done():
		case <-time.After(5 * time.Second):
		}
	}
	labtest.WaitFor(t, time.Minute, "cp1's status to list w1 as retired", func() error {
		out, err := labtest.ChalkctlAt(t, nil, c.file, "status", "cp1")
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		if !strings.Contains(out, "retired names: w1") {
			return errors.New(out)
		}
		return nil
	})
}
