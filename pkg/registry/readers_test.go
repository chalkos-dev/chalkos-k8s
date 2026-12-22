package registry_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/trustlists"

	"github.com/chalkos-dev/chalkos-k8s/pkg/registry"
	"github.com/chalkos-dev/chalkos-k8s/pkg/registry/registrytest"
)

// TestReaderCAsRead proves that node and admin certificates of a reader CA can pull an image but
// cannot upload or collect garbage. Without the reader CA the pull is refused too, with a message
// that mentions reader CAs.
func TestReaderCAsRead(t *testing.T) {
	now := time.Now()
	lab, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	edge, err := pki.NewClusterCA("edge", now)
	if err != nil {
		t.Fatal(err)
	}
	labAdmin, err := pki.IssueClient(lab, "alice", pki.RoleAdmin, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	edgeIssuer, err := pki.NewNodeIssuer(edge, "edge", now)
	if err != nil {
		t.Fatal(err)
	}
	edgeNode, err := pki.IssueNode(edgeIssuer, pki.NodeNames{CommonName: "router"}, now)
	if err != nil {
		t.Fatal(err)
	}
	edgeAdmin, err := pki.IssueClient(edge, "bob", pki.RoleAdmin, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	img, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, readers := range []bool{false, true} {
		var o registrytest.Options
		if readers {
			o.ReaderCAs = edge.Certificate
		}
		reg := registrytest.StartWith(t, lab, o)
		ref, err := name.ParseReference(reg.Host + "/ghcr.io/example/node:v1")
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img, remote.WithTransport(reg.Transport(t, &labAdmin))); err != nil {
			t.Fatalf("readers %v: the lab admin's push: %v", readers, err)
		}
		for who, cert := range map[string]*pki.CertKey{"edge node": &edgeNode, "edge admin": &edgeAdmin} {
			transport := reg.Transport(t, cert)
			_, err := remote.Image(ref, remote.WithTransport(transport))
			switch {
			case readers && err != nil:
				t.Errorf("%s's pull with the reader CA: %v", who, err)
			case !readers && (err == nil || !strings.Contains(err.Error(), "or of a reader CA; this one does not verify")):
				t.Errorf("%s's pull without the reader CA: %v", who, err)
			}
			for _, path := range []string{"/v2/ghcr.io/example/node/blobs/uploads/", registry.GCPath} {
				req, err := http.NewRequest(http.MethodPost, "https://"+reg.Host+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := transport.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("readers %v: %s's POST %s: %d, want 401", readers, who, path, resp.StatusCode)
				}
			}
		}
	}
}

// TestReaderCAsRefused proves that the registry does not start if its reader CAs are not PEM
// certificates.
func TestReaderCAsRefused(t *testing.T) {
	now := time.Now()
	lab, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := pki.NewNodeIssuer(lab, "lab", now)
	if err != nil {
		t.Fatal(err)
	}
	node, err := pki.IssueNode(issuer, pki.NodeNames{CommonName: "registry"}, now)
	if err != nil {
		t.Fatal(err)
	}
	c := registrytest.Files(t, t.TempDir(), lab, issuer, node, trustlists.File{})
	c.ReaderCAs = "edge"
	if _, err := registry.New(context.Background(), c); err == nil || !strings.Contains(err.Error(), "reader CAs: ") {
		t.Errorf("New = %v", err)
	}
}
