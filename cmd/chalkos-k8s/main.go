// chalkos-k8s runs the k8s flavor's commands on a node:
//
//	chalkos-k8s render cluster IMAGEFACTS
//	chalkos-k8s check cluster DIR
//	chalkos-k8s render registry MARK
//	chalkos-k8s render frr
//	chalkos-k8s render bfd MARK
//	chalkos-k8s prepare [--vxlan-rule]
//	chalkos-k8s vxlan-rule [FILE]
//	chalkos-k8s controlplane [--firewall-mark MARK]
//	chalkos-k8s containerd-config FILE
//	chalkos-k8s registry-mirrors
//	chalkos-k8s registry-credentials
//	chalkos-k8s credential-provider
//	chalkos-k8s agent
//	chalkos-k8s vip
//
// The render commands read the node's documents on standard input and write an output into the
// directory $OUT:
//   - render cluster writes the output k8s-cluster: the cluster and the node's Kubernetes settings.
//     IMAGEFACTS are the flavor facts of the image.
//   - render registry writes k8s-registry: the port of the cluster registry on a node that serves
//     it, and the firewall table that marks the port with MARK.
//   - render frr writes k8s-frr: FRR's config for the node's BGPSpeaker and BGPPeers.
//   - render bfd writes k8s-bfd: the firewall table that marks the peers' BFD packets with MARK.
//
// check cluster checks what render cluster wrote into DIR.
//
// The other commands run in the node's units. Those that need secrets read them from
// $CREDENTIALS_DIRECTORY:
//   - prepare picks the node's addresses and writes the kubelet's files. On a control plane it also
//     writes the certificates and static pods. With --vxlan-rule it then fills the firewall's VXLAN
//     table. On a node in no cluster it prepares nothing and succeeds.
//   - vxlan-rule fills that table from FILE, which prepare writes. Without FILE it empties
//     the table.
//   - controlplane creates etcd's directory on a control plane. With --firewall-mark it also loads
//     the table that marks TCP to ports 6443, 2379 and 2380 with MARK. On a worker it deletes the
//     table.
//   - containerd-config writes the Cluster document's pod sandbox image to FILE, which containerd
//     imports.
//   - registry-mirrors writes containerd's hosts.toml for each registry in the Mirror, Registry and
//     ClusterRegistry documents. It also writes the node's certificate and key, which containerd
//     presents to the cluster registry and to the host of each Registry with
//     clientCertificate: cluster.
//   - registry-credentials writes the files of the kubelet's credential provider from the Registry
//     documents and their passwords.
//   - credential-provider is that provider, run by the kubelet. It reads a
//     CredentialProviderRequest on standard input and writes the response on standard output.
//   - agent runs the node's agent. On a control plane it runs the control plane's loop and renews
//     its certificates, or joins the node to the cluster. SIGHUP reloads the control plane's loop.
//   - vip runs a control plane's VIP election.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/credprovider"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/render"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/units"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/vxlan"
	"github.com/chalkos-dev/chalkos/pkg/refusals"
	"github.com/chalkos-dev/chalkos/pkg/tool"
)

const usage = `usage:
  chalkos-k8s render cluster IMAGEFACTS
  chalkos-k8s check cluster DIR
  chalkos-k8s render registry MARK
  chalkos-k8s render frr
  chalkos-k8s render bfd MARK
  chalkos-k8s prepare [--vxlan-rule]
  chalkos-k8s vxlan-rule [FILE]
  chalkos-k8s controlplane [--firewall-mark MARK]
  chalkos-k8s containerd-config FILE
  chalkos-k8s registry-mirrors
  chalkos-k8s registry-credentials
  chalkos-k8s credential-provider
  chalkos-k8s agent
  chalkos-k8s vip`

func main() {
	if err := run(os.Args[1:]); err != nil {
		printRefusal(err)
		fmt.Fprintln(os.Stderr, "chalkos-k8s:", err)
		os.Exit(1)
	}
}

// printRefusal prints a renderer's refusal on standard output in the format of package refusals, so
// that chalkd can report the reason and not only a failure. The message may quote values of the
// documents. Those never contain a secret's value.
func printRefusal(err error) {
	r, ok := errors.AsType[*refusals.Error](err)
	if !ok {
		return
	}
	x := r.Refusal
	x.Message = refusals.Printable(x.Message)
	if x.Check() != nil {
		return
	}
	if data, err := refusals.Encode([]refusals.Refusal{x}); err == nil {
		_, _ = os.Stdout.Write(data)
	}
}

// renderOutput reads the renderer's input on standard input and runs r, which writes into $OUT.
func renderOutput(r func(render.Input, string) error) error {
	out := os.Getenv("OUT")
	if out == "" {
		return errors.New("OUT names no directory to render into")
	}
	in, err := render.ReadInput(os.Stdin)
	if err != nil {
		return err
	}
	return r(in, out)
}

func run(args []string) error {
	switch {
	case len(args) == 3 && args[0] == "render" && args[1] == "cluster":
		out := os.Getenv("OUT")
		if out == "" {
			return errors.New("OUT names no directory to render into")
		}
		in, err := render.ReadInput(os.Stdin)
		if err != nil {
			return err
		}
		return render.Cluster(in, args[2], out)
	case len(args) == 3 && args[0] == "render" && (args[1] == "registry" || args[1] == "bfd"):
		mark, err := units.ParseMark(args[2])
		if err != nil {
			return err
		}
		if args[1] == "bfd" {
			return renderOutput(func(in render.Input, out string) error { return render.BFD(in, mark, out) })
		}
		return renderOutput(func(in render.Input, out string) error { return render.Registry(in, mark, out) })
	case len(args) == 2 && args[0] == "render" && args[1] == "frr":
		return renderOutput(render.FRR)
	case len(args) == 3 && args[0] == "check" && args[1] == "cluster":
		return render.CheckCluster(args[2])
	case len(args) >= 1 && args[0] == "prepare" && (len(args) == 1 || len(args) == 2 && args[1] == "--vxlan-rule"):
		var firewall node.Firewall
		if len(args) == 2 {
			firewall = node.VXLANRule(vxlan.Default())
		}
		return node.State{Paths: node.DefaultPaths()}.Prepare(time.Now(), node.WaitForAddresses, firewall)
	case len(args) >= 1 && len(args) <= 2 && args[0] == "vxlan-rule":
		var file string
		if len(args) == 2 {
			file = args[1]
		}
		return vxlan.Default().Apply(file)
	case len(args) >= 1 && args[0] == "controlplane" && (len(args) == 1 || len(args) == 3 && args[1] == "--firewall-mark"):
		var mark string
		if len(args) == 3 {
			m, err := units.ParseMark(args[2])
			if err != nil {
				return fmt.Errorf("--firewall-mark %w", err)
			}
			mark = m
		}
		return units.ControlPlane(context.Background(), tool.ExecRunner{}, units.RunDir, units.EtcdDir, mark)
	case len(args) == 2 && args[0] == "containerd-config":
		return units.ContainerdConfig(units.RunDir, args[1])
	case len(args) == 1 && args[0] == "registry-mirrors":
		return units.RegistryMirrors(units.RunDir, units.CertsDir, os.Getenv("CREDENTIALS_DIRECTORY"))
	case len(args) == 1 && args[0] == "registry-credentials":
		return units.RegistryCredentials(units.RunDir, os.Getenv("CREDENTIALS_DIRECTORY"), kubernetes.CredentialProviderDir)
	case len(args) == 1 && (args[0] == "agent" || args[0] == "vip"):
		return runAgent(args[0] == "vip")
	case len(args) == 1 && args[0] == "credential-provider":
		return credprovider.Provide(kubernetes.CredentialProviderDir, os.Stdin, os.Stdout)
	}
	return errors.New(usage)
}
