package registry_test

import (
	"crypto/tls"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/chalkbuild"
	"github.com/chalkos-dev/chalkos/pkg/clientfile"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/ociimage"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"
	"github.com/chalkos-dev/chalkos/pkg/pki"

	"github.com/chalkos-dev/chalkos-k8s/pkg/registry/registrytest"
)

// TestOSImageThroughTheClusterRegistry pushes a chalkos OS image below ghcr.io/ to the registry
// with chalkbuild push's --ca and --client-file, as the docs push one, and reads it with chalkos's
// ociimage.Read through the sources that a Mirror of ghcr.io at <endpoint>/v2/ghcr.io and a
// Registry with clientCertificate: cluster give: as a lab node with ca: cluster, as an edge node of
// a reader CA with ca of the lab's PEM, and refused to the edge node when the registry has no
// reader CAs.
func TestOSImageThroughTheClusterRegistry(t *testing.T) {
	now := time.Now()
	lab, err := pki.NewClusterCA("lab", now)
	if err != nil {
		t.Fatal(err)
	}
	edge, err := pki.NewClusterCA("edge", now)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caFile, clientFile := filepath.Join(dir, "cluster-ca.pem"), filepath.Join(dir, "admin.json")
	admin, err := clientfile.New("image-push", pki.RoleAdmin, lab, lab.Certificate, "lab", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	data, err := admin.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caFile, []byte(lab.Certificate), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	labNode := reader(t, lab, "lab", "cp1")
	edgeNode := reader(t, edge, "edge", "router")
	h, contract := ocitest.Header(), ocitest.Contract()
	contract.Metadata = []byte(`{"schemaVersion": 0, "id": "chalkos", "name": "node-metal", "platform": "metal", "rootHash": "` + h.RootHash + `", "kinds": []}`)
	img, err := ociimage.NewManifests(t.Context(), ocitest.Image(t, h, contract))
	if err != nil {
		t.Fatal(err)
	}

	for _, readers := range []bool{true, false} {
		var o registrytest.Options
		if readers {
			o.ReaderCAs = edge.Certificate
		}
		reg := registrytest.StartWith(t, lab, o)
		pushed, err := chalkbuild.Registry{CA: caFile, ClientFile: clientFile}.Push(t.Context(), img, reg.Host+"/ghcr.io/example/node-metal:v3")
		if err != nil {
			t.Fatalf("push: %v", err)
		}
		ref := "ghcr.io/example/node-metal@" + pushed[strings.LastIndex(pushed, "@")+1:]
		mirror := fmt.Sprintf(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec:
  registry: ghcr.io
  endpoints: [https://%s/v2/ghcr.io]
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cp1}
spec:
  host: %q
  clientCertificate: cluster
  ca: `, reg.Host, reg.Host)
		for who, c := range map[string]struct {
			ca     string
			reader ociimage.Reader
			reads  bool
		}{
			"lab node":  {"cluster", labNode, true},
			"edge node": {fmt.Sprintf("%q", lab.Certificate), edgeNode, readers},
		} {
			docs, err := config.Parse(strings.NewReader(mirror + c.ca + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			regs, err := config.RegistriesOf(docs, nil)
			if err != nil {
				t.Fatal(err)
			}
			sources, err := ociimage.RegistrySources(ref, regs, c.reader)
			if err != nil || len(sources) != 2 {
				t.Fatalf("%s: sources %+v, %v", who, sources, err)
			}
			a, err := ociimage.Read(t.Context(), ref, sources[:1]) // the mirror alone, never ghcr.io
			switch {
			case c.reads && err != nil:
				t.Errorf("readers %v: %s's read: %v", readers, who, err)
			case c.reads && a.Reference != ref:
				t.Errorf("readers %v: %s read %s, want %s", readers, who, a.Reference, ref)
			case !c.reads && (err == nil || !strings.Contains(err.Error(), "or of a reader CA")):
				t.Errorf("readers %v: %s's read = %v, want a refusal that names reader CAs", readers, who, err)
			}
		}
	}
}

// reader is the node name of the cluster whose CA is ca, as its chalkd reads: verifying a host by
// ca and presenting its node certificate.
func reader(t *testing.T, ca pki.CertKey, cluster, name string) ociimage.Reader {
	t.Helper()
	issuer, err := pki.NewNodeIssuer(ca, cluster, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	node, err := pki.IssueNode(issuer, pki.NodeNames{CommonName: name}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(node.Certificate), []byte(node.Key))
	if err != nil {
		t.Fatal(err)
	}
	roots, err := pki.BundlePool(ca.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	return ociimage.Reader{
		ClusterCAs:  roots,
		Certificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &pair, nil },
	}
}
