// Command certs writes files for the VM check registry, from a new cluster CA. They belong to a
// node that serves the cluster registry at 127.0.0.1, IPV4 and IPV6, and to its clients. The client
// directories have the layout of skopeo's --cert-dir: client.cert, client.key and ca.crt.
//
//   - credentials/: the node's certificate and key, as chalkd provides them to k8s-registry.
//
//   - trust/: the node's trust, as chalkd keeps it in /run/chalkos/node.
//
//   - admin/ and reader/: a client certificate and key of the role, with the cluster CA.
//
//   - anonymous/: only the cluster CA, ca.crt.
//
//   - other/: a node certificate and key of a second cluster's CA. Its ca.crt is the first
//     cluster's CA, which verifies the registry.
//
//   - reader-cas.pem: the second cluster's CA, as the registry's reader CAs.
//
//   - puller/credentials/: the certificate and key of other/, as chalkd provides them to
//     k8s-registry-mirrors.
//
//   - puller/expired-credentials/: the same for the certificate that the node had before. It
//     expired a year ago.
//
//   - puller/documents/<case>/: documents of the second cluster's node, as chalkd keeps them in
//     /run/chalkos. A Registry names the registry at each of its three addresses, a Mirror sends
//     registry.k8s.io to the IPv4 address, and another sends ghcr.io to the IPv6 address. In the
//     case complete, each Registry has the first cluster's CA as PEM and clientCertificate: cluster.
//     The cases no-ca and no-client-certificate leave out one of the two.
//
//     certs DIR IPV4 IPV6
package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/config/slot"
	"github.com/chalkos-dev/chalkos/pkg/nodetrust"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/trustlists"
)

func main() {
	if len(os.Args) != 4 || net.ParseIP(os.Args[2]) == nil || net.ParseIP(os.Args[3]) == nil {
		fmt.Fprintln(os.Stderr, "usage: certs DIR IPV4 IPV6")
		os.Exit(2)
	}
	if err := write(os.Args[1], os.Args[2], os.Args[3], time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "certs:", err)
		os.Exit(1)
	}
}

// pullerDocuments are the documents of a node that pulls from the registry at an IPv4 and an IPv6
// address and on localhost. The third value is the rest of each Registry's spec.
const pullerDocuments = `apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: ipv4}
spec: {host: "%[1]s:5000"%[3]s}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: ipv6}
spec: {host: "[%[2]s]:5000"%[3]s}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: localhost}
spec: {host: "127.0.0.1:5000"%[3]s}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: kubernetes}
spec: {registry: registry.k8s.io, endpoints: ["https://%[1]s:5000/v2/registry.k8s.io"]}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec: {registry: ghcr.io, endpoints: ["https://[%[2]s]:5000/v2/registry.k8s.io"]}
`

func write(dir, ipv4, ipv6 string, now time.Time) error {
	clusterCA, err := pki.NewClusterCA("lab", now)
	if err != nil {
		return err
	}
	nodeIssuer, err := pki.NewNodeIssuer(clusterCA, "lab", now)
	if err != nil {
		return err
	}
	addresses := []net.IP{net.IPv4(127, 0, 0, 1), net.ParseIP(ipv4), net.ParseIP(ipv6)}
	node, err := pki.IssueNode(nodeIssuer, pki.NodeNames{CommonName: "r1", IPs: addresses}, now)
	if err != nil {
		return err
	}
	files := map[string]string{
		filepath.Join("credentials", nodetrust.CertificateCredential): node.Certificate,
		filepath.Join("credentials", nodetrust.KeyCredential):         node.Key,
		filepath.Join("anonymous", "ca.crt"):                          clusterCA.Certificate,
	}
	// The second cluster is two years old, so that a certificate of its node can have expired: a
	// node certificate is valid for a year and not before its CA.
	twoYearsAgo := now.AddDate(-2, 0, 0)
	otherCA, err := pki.NewClusterCA("edge", twoYearsAgo)
	if err != nil {
		return err
	}
	otherIssuer, err := pki.NewNodeIssuer(otherCA, "edge", twoYearsAgo)
	if err != nil {
		return err
	}
	expired, err := pki.IssueNode(otherIssuer, pki.NodeNames{CommonName: "router"}, twoYearsAgo)
	if err != nil {
		return err
	}
	other, err := pki.IssueNode(otherIssuer, pki.NodeNames{CommonName: "router"}, now)
	if err != nil {
		return err
	}
	files[filepath.Join("other", "client.cert")] = other.Certificate
	files[filepath.Join("other", "client.key")] = other.Key
	files[filepath.Join("other", "ca.crt")] = clusterCA.Certificate
	files["reader-cas.pem"] = otherCA.Certificate
	files[filepath.Join("puller", "credentials", nodetrust.CertificateCredential)] = other.Certificate
	files[filepath.Join("puller", "credentials", nodetrust.KeyCredential)] = other.Key
	files[filepath.Join("puller", "expired-credentials", nodetrust.CertificateCredential)] = expired.Certificate
	files[filepath.Join("puller", "expired-credentials", nodetrust.KeyCredential)] = expired.Key
	for _, role := range []pki.Role{pki.RoleAdmin, pki.RoleReader} {
		c, err := pki.IssueClient(clusterCA, "check-"+string(role), role, 24*time.Hour, now)
		if err != nil {
			return err
		}
		files[filepath.Join(string(role), "client.cert")] = c.Certificate
		files[filepath.Join(string(role), "client.key")] = c.Key
		files[filepath.Join(string(role), "ca.crt")] = clusterCA.Certificate
	}
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			return err
		}
	}
	ca := fmt.Sprintf(", ca: %q", clusterCA.Certificate)
	const clientCertificate = ", clientCertificate: cluster"
	for name, registryFields := range map[string]string{
		"complete":              ca + clientCertificate,
		"no-ca":                 clientCertificate,
		"no-client-certificate": ca,
	} {
		yaml := fmt.Sprintf(pullerDocuments, ipv4, ipv6, registryFields)
		documents, err := config.Parse(strings.NewReader(yaml))
		if err != nil {
			return err
		}
		runDir := filepath.Join(dir, "puller", "documents", name)
		if err := slot.WriteRuntime(runDir, documents, nil, nil); err != nil {
			return err
		}
	}
	return nodetrust.Write(filepath.Join(dir, "trust"), clusterCA.Certificate, trustlists.File{Cluster: "lab", NodeIssuer: nodeIssuer.Certificate}, node.Certificate)
}
