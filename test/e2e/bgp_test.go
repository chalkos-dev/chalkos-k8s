package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// bgpLab is the metadata.name of bgp-lab.yaml, which chalklab uses to name the lab's state
// directory.
const bgpLab = "k8s-bgp"

// netCluster is the Cluster of r1 in bgp.yaml. Its secrets file is a copy of CHALKLAB_NET_SECRETS,
// net.json in bgp.yaml.
const netCluster = "net"

// k1Address is the address of node0 on k1, which k1's FRR announces to r1.
const k1Address = "fd00:131::10/128"

// k1Session matches k1's established session with r1 on enp0s3, with BFD up, in the BGP block of
// chalkctl status k1.
var k1Session = regexp.MustCompile(`(?m)^\s*r1\s+enp0s3\s+Established\s+\S+\s+\d+\s+\d+\s+up\s*$`)

// r1Session matches r1's established session with k1 on enp0s3 in r1's BGP block.
var r1Session = regexp.MustCompile(`(?m)^\s*default\s+k1\s+enp0s3\s+Established\s`)

// TestKubernetesBGP proves that a k8s node exchanges routes with a router over BGP. chalklab boots
// k1, a k8s node of 1536 MiB that is not in a Kubernetes cluster, and r1, a chalkos-router router
// of 768 MiB. k1's BGPSpeaker and BGPPeer run an unnumbered session under BFD with r1 on the
// fabric. The status of both shows it established, k1's with BFD up. r1 learns k1's node0 address,
// and k1 takes r1's default route.
//
// It also proves that the boot of a node without a Kubernetes cluster is healthy, on k1.
//
// k1 and r1 are in two clusters, lab and net, with their own secrets files. chalklab therefore
// writes a client file per cluster, and each command uses that of its node's cluster.
func TestKubernetesBGP(t *testing.T) {
	labtest.RequireEnv(t, "CHALKLAB_CHALKLAB", "CHALKLAB_CHALKCTL", "CHALKLAB_SECRETS", "CHALKLAB_NET_SECRETS", "CHALKLAB_FIXTURES", "CHALKOS_K8S_IMAGE_DIR", "CHALKOS_K8S_ROUTER_IMAGE_DIR")
	dir := labtest.VMDir(t)
	file := filepath.Join(fixtures, "bgp.yaml")
	labSecrets(t, file)
	writableSecrets(t, file, netCluster, os.Getenv("CHALKLAB_NET_SECRETS"), "net.json")
	labtest.StartNTP(t)
	l := labtest.StartLab(t, dir, bgpLab, filepath.Join(fixtures, "bgp-lab.yaml"))
	state := filepath.Join(l.State, "chalkos.yaml")
	// chalkctl runs a command on a node of cluster with the cluster's client file.
	chalkctl := func(cluster string, args ...string) (string, error) {
		client := filepath.Join(l.State, "chalkctl-"+cluster+".json")
		return labtest.Chalkctl(t, append(args, "--file", state, "--cluster", cluster, "--client", client)...)
	}
	nodes := map[string]struct {
		cluster string
		session *regexp.Regexp
	}{"k1": {clusterName, k1Session}, "r1": {netCluster, r1Session}}
	for name, n := range nodes {
		labtest.WaitFor(t, 5*time.Minute, name+"'s BGP session established", func() error {
			out, err := chalkctl(n.cluster, "status", name)
			if err != nil {
				return err
			}
			if !n.session.MatchString(out) {
				return errors.New(out)
			}
			return nil
		})
	}
	// Should the fixture ever give k1 a cluster, the check of its health would prove nothing.
	if out, err := chalkctl(clusterName, "status", "k1"); err != nil || !strings.Contains(out, "kubernetes: no cluster") {
		t.Fatalf("the status of k1 does not say that it is in no cluster: %v\n%s", err, out)
	}
	waitForHealthyBoot(t, l.Nodes["k1"], "k1")
	labtest.WaitFor(t, 2*time.Minute, "r1's route to k1's node0", func() error {
		out, err := chalkctl(netCluster, "router", "routes", "--node", "r1", "--prefix", k1Address)
		if err != nil {
			return err
		}
		if !strings.Contains(out, "bgp") {
			return errors.New(out)
		}
		return nil
	})
	labtest.WaitFor(t, 2*time.Minute, "k1's default route from r1", func() error {
		out, err := chalkctl(clusterName, "node", "diag", "k1", "bgp-route", "prefix=::/0")
		if err != nil {
			return err
		}
		if !strings.Contains(out, "best") {
			return errors.New(out)
		}
		return nil
	})
}

// waitForHealthyBoot waits until the node name passes the health check of a boot, which requires
// the units in chalkos.upgrade.healthUnits to be active and asks the hook node-health. chalkctl
// status does not run that check, so the test asks chalkd for it.
func waitForHealthyBoot(t *testing.T, n *labtest.Node, name string) {
	t.Helper()
	conn := labtest.DialNode(t, n, name, labtest.ClientCertificate(t, pki.RoleReader))
	defer conn.Close()
	labtest.WaitFor(t, 5*time.Minute, name+"'s boot found healthy", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		status, err := conn.Status(ctx, &nodev1.StatusRequest{CheckHealth: true})
		if err != nil {
			return err
		}
		if health := status.GetBoot().GetHealth(); !health.GetHealthy() {
			return fmt.Errorf("its boot is not healthy: %s", health.GetError())
		}
		return nil
	})
}
