// Package node prepares a node's Kubernetes files at boot. It picks the node's address and writes
// the kubelet's credentials, kubeconfig and flags from the node's materials and identity. On
// control-plane nodes it also writes the control plane's certificates and, once bootstrapped, its
// static pods.
package node

import (
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
)

// inputs are what the node's Kubernetes files are generated from.
type inputs struct {
	secrets kpki.Secrets
	cluster kubernetes.Cluster
	// node is the node's identity. It includes the addresses once the preparation picked them.
	node kubernetes.Node
}

// load reads the node's materials, its cluster file and its identity, and checks that they belong
// together. It returns ErrNoCluster on a node in no cluster, even if the node holds materials.
func (s State) load() (inputs, error) {
	inCluster, err := marked(s.Cluster)
	if err != nil {
		return inputs{}, err
	}
	if !inCluster {
		return inputs{}, ErrNoCluster
	}
	secrets, err := s.ReadSecrets()
	if err != nil {
		return inputs{}, err
	}
	in, err := s.readClusterNode()
	if err != nil {
		return inputs{}, err
	}
	in.secrets = secrets
	if err := in.check(); err != nil {
		return inputs{}, err
	}
	return in, nil
}

// readClusterNode reads the node's cluster file and its identity, without the materials.
func (s State) readClusterNode() (inputs, error) {
	c, err := kubernetes.ReadCluster(s.Cluster)
	if err != nil {
		return inputs{}, err
	}
	n, err := kubernetes.ReadNode(s.NodeFile)
	if err != nil {
		return inputs{}, err
	}
	return inputs{cluster: c, node: n}, nil
}

// check checks that the materials belong to the cluster file and the node's identity.
func (in inputs) check() error {
	if in.secrets.Kind() != in.cluster.Kind {
		return fmt.Errorf("the node's materials are a %s's, but its config gives it the type %s", in.secrets.Kind(), in.cluster.Kind)
	}
	if in.secrets.Kind() == kubernetes.KindWorker && in.secrets.Node() != in.node.Name {
		return fmt.Errorf("the node's kubelet certificate is for node %s, not %s", in.secrets.Node(), in.node.Name)
	}
	return nil
}

// Prepare prepares the node's Kubernetes files in this order:
//   - It picks the node's address and writes the kubelet's files.
//   - On a control plane it writes the certificates, unless those of an earlier preparation or
//     renewal still fit, and, once bootstrapped, the static pods, unless an etcd that a recovery
//     forced may still run.
//   - It lets the firewall, if any, accept VXLAN to the address.
//   - It marks the node as prepared.
//
// Without a cluster or without materials there is nothing to prepare. Prepare then removes the
// kubelet's files, accepts no VXLAN and marks the node as prepared.
//
// Without an address, or on any other failure, the node keeps none of these files. Its kubelet then
// does not start and no VXLAN is accepted. PrepareError says why.
func (s State) Prepare(now time.Time, resolve Resolver, firewall Firewall) error {
	// chalkd renews the control plane's certificates only between preparations.
	unlock, err := s.lockPKI(true)
	if err != nil {
		return err
	}
	defer unlock()
	for _, f := range []string{s.PreparedMarker(), s.PrepareError()} {
		if err := removeIfExists(f); err != nil {
			return err
		}
	}
	err = s.prepare(now, resolve)
	if err == nil && firewall != nil {
		err = firewall(s.Paths)
	}
	if err == nil {
		if err = markAt(s.PreparedMarker(), now); err == nil {
			return nil
		}
	}
	// Remove everything from an earlier attempt. Otherwise the kubelet could start with old files,
	// the control plane could use certificates for the old address, and VXLAN could still reach
	// that address.
	for _, path := range []string{s.KubeletDir(), s.Manifests(), s.PKI, s.OldPKI(), s.PKI + ".new", s.NodeIP(), s.VXLAN()} {
		if rerr := os.RemoveAll(path); rerr != nil {
			log.Print(rerr)
		}
	}
	if firewall != nil {
		if ferr := firewall(s.Paths); ferr != nil {
			log.Print(ferr)
		}
	}
	// Once the node has materials, the agent reports the reason in the node's status and health.
	// chalkd reports it in the error of a delivery whose effects could not restart the units. The
	// errors never contain key material.
	if werr := atomicfile.WriteFile(s.PrepareError(), []byte(err.Error()+"\n"), 0o644); werr != nil {
		log.Print(werr)
	}
	return err
}

func (s State) prepare(now time.Time, resolve Resolver) error {
	// If this attempt fails, the previously picked address must be gone.
	for _, f := range []string{s.NodeIP(), s.VXLAN()} {
		if err := removeIfExists(f); err != nil {
			return err
		}
	}
	in, err := s.load()
	if errors.Is(err, ErrNoCluster) || errors.Is(err, ErrNoMaterials) {
		log.Print(err)
		// A control plane's certificates and manifests stay: its static pods run until the reboot
		// and mount the certificates.
		return os.RemoveAll(s.KubeletDir())
	}
	if err != nil {
		return err
	}
	picked, err := s.pickAddresses(in.cluster, in.node, resolve)
	if err != nil {
		return err
	}
	for _, a := range picked {
		in.node.IPs = append(in.node.IPs, a.IP)
	}
	kubeletCert := in.secrets.Kubelet
	if in.cluster.Kind == kubernetes.KindControlPlane {
		if err := s.updateCertificates(in, now); err != nil {
			return err
		}
		issued, err := kpki.IssueKubeletClient(in.secrets.CA, in.node.Name, now)
		if err != nil {
			return err
		}
		kubeletCert = &issued
	}
	if err := s.writeKubeletFiles(in, *kubeletCert, now); err != nil {
		return err
	}
	// Write the addresses after the certificates that include them. Bootstrap relies on this order.
	if err := atomicfile.WriteFile(s.NodeIP(), nodeIPFile(in.node.IPs), 0o644); err != nil {
		return err
	}
	if err := atomicfile.WriteFile(s.VXLAN(), vxlanAccept(picked, in.cluster.VXLANSources()).Marshal(), 0o644); err != nil {
		return err
	}
	// Write the kubeconfig last, because the kubelet starts once it exists.
	kubeconfig, err := kpki.Kubeconfig{
		Name:       "chalkos",
		Server:     in.cluster.Endpoint,
		CAFile:     s.KubeletCA(),
		ClientFile: s.KubeletClient(),
	}.Encode()
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(s.Kubeconfig(), kubeconfig, 0o644); err != nil {
		return err
	}
	if in.cluster.Kind != kubernetes.KindControlPlane {
		return nil
	}
	if err := os.MkdirAll(s.Manifests(), 0o755); err != nil {
		return err
	}
	// An interrupted leave may have kept the bootstrapped marker although the node's member is
	// gone.
	if renders, err := s.rendersStaticPods(); err != nil || !renders {
		return err
	}
	if err := s.CheckEtcdData(); err != nil {
		return err
	}
	// Read the addresses and certificates back, so that the static pods are rendered from what is
	// on disk.
	if in.node.IPs, err = s.ReadNodeIPs(); err != nil {
		return fmt.Errorf("the node's addresses: %w", err)
	}
	if err := s.renderFrom(in, ""); !errors.Is(err, ErrForcedEtcd) {
		return err
	}
	// The agent stops that etcd and then renders the static pods.
	log.Printf("not rendering the static pods: %v", ErrForcedEtcd)
	return nil
}
