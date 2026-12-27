---
title: "From seven kinds to a running kubelet"
description: "How a node's documents become the files under /run/k8s, and how k8s-prepare and the materials start its kubelet"
---

# From seven kinds to a running kubelet

Chapter 2 of [the course](../index.md#the-course). It takes about 35 minutes: 15 for
this page and 20 for its readings. The homework is optional.

## The problem

A kubelet starts from files: a configuration, flags, a kubeconfig, a client certificate and a CA
bundle. On most distributions a tool writes them once, and an administrator edits them later. A
chalkos node has no shell and no file to edit. It has what a delivery brings: the documents of
its config and the materials of its type. Its `/run` is empty after every boot.

So the flavor derives every file the kubelet reads from these two inputs, at every boot and after
every delivery that changes them. It also has to know when no kubelet may start: on a node in no
cluster, on a node that holds no certificate yet, and on a node whose inputs contradict each
other. This chapter follows one worker from its install to a registered Node.

## The picture

Seven kinds of the group `k8s.chalkos.dev` describe a cluster. The first three become the
kubelet's files:

| Kind | Exists on | Read on the node by |
| --- | --- | --- |
| `Node` | every image | the output `k8s-cluster`, `k8s-controlplane.service` |
| `Cluster` | every image | the output `k8s-cluster`, `k8s-containerd-config.service` |
| `Flannel` | images with flannel | the output `k8s-cluster` |
| `Addon` | every image | `k8s-agent.service` |
| `ClusterRegistry` | images with the cluster registry | the output `k8s-registry`, `k8s-registry-mirrors.service` |
| `BGPSpeaker`, `BGPPeer` | images with BGP | the outputs `k8s-frr` and `k8s-bfd` |

Five ideas carry the way from these documents to a kubelet:

- The units that start the kubelet read no document. The output `k8s-cluster` renders the node's
  documents into two files: `cluster.json`, the cluster as this node sees it, and `node.json`,
  the node's own settings. A renderer or a check that fails refuses the delivery, so a label the
  kubelet would not start with never reaches a unit.
- The type of a node decides what runs. `spec.type` of the `Node` document is `controlplane` or
  `worker`, and both boot the same image. The renderer writes the type into `cluster.json` as
  `kind`, and the programs of the flavor branch on that field.
- The materials decide whether a kubelet runs. The image declares six materials and one leaf
  certificate, shares them by role and grants them to units. A control plane holds every CA with
  its key. A worker holds the certificates of two CAs and a client certificate for its kubelet.
  A unit is granted only what the node holds, and a node that holds nothing runs no kubelet.
- `k8s-prepare.service` joins the two inputs. It checks that the materials and the output belong
  together and writes the kubelet's files below `/run/k8s`. The kubeconfig comes last, and
  `kubelet.service` starts only if that file exists. A preparation that fails removes what it
  wrote and leaves its reason in `/run/k8s/prepare.error`.
- The image fixes containerd, and small units add what the config decides: the pod sandbox's
  image, the mirrors of each registry and the kubelet's registry credentials.

### One worker, from its install to a registered Node

`w1` is a worker of a cluster whose control plane runs. Step through its first hours. Before
each step, say which box acts next and what it needs to find.

<figure class="course-figure" id="fig-kubelet">
--8<-- "docs/how-it-works/course/figures/kubelet-path.svg"
<figcaption>The parts between a delivery and a registered Node. The two inputs are on the left: the documents and the materials.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-kubelet" markdown>

1. The install wrote the config of `w1` into its slot: a `Node` of the type `worker`, the
   cluster's `Cluster` and `Flannel`, and the `Endpoint` of the API server. An install carries no
   Kubernetes materials.
   { data-lit="chalkctl f-deliver" data-set="documents=written materials=empty" data-text="chalkctl-note='chalkctl install: the config alone' materials-note='none yet'" }
2. At boot, `chalkos-config.service` renders every output. For `k8s-cluster` it runs
   `chalkos-k8s render cluster` and passes it the node's name and the documents of the output's
   `inputs` on standard input. The renderer writes `cluster.json` and `node.json` into `$OUT`,
   and the output's check, `chalkos-k8s check cluster`, reads both back.
   { data-lit="f-docs f-render" data-set="render=trusted output=written" data-text="render-note='rendered and checked' output-note='cluster.json: kind worker; node.json: nodeName w1'" }
3. Two units write containerd's part of the config. `k8s-containerd-config.service` writes the
   sandbox image of the `Cluster` document to `/run/containerd/conf.d/k8s.toml` before containerd
   starts. `k8s-registry-mirrors.service` writes a `hosts.toml` for each registry below
   `/run/containerd/certs.d`. containerd runs, and nothing asks it for a pod.
   { data-lit="f-cconfig" data-set="cconfig=written containerd=active" data-text="containerd-note='runs, and has no pods'" }
4. `k8s-prepare.service` starts and finds `cluster.json`. It reads its credentials and finds
   none. It logs `the node has no Kubernetes materials`, writes no file for the kubelet and
   marks the node as prepared all the same. `kubelet.service` finds no kubeconfig, so its
   condition fails. The node's status reads `kubernetes: worker, no materials`.
   { data-lit="f-output" data-set="prepare=trusted run=empty kubelet=empty" data-text="prepare-note='done: nothing to prepare' run-note='the marker prepared' kubelet-note='waits: no kubeconfig'" }
5. The operator applies the cluster's config, and chalkctl delivers `w1` its first materials: the
   certificates of the CAs `ca` and `kubeletServingCA`, and the leaf `kubeletClient` with its
   key, for the name `system:node:w1`. Before the delivery changes the node, chalkd calls the
   hook `check-delivery`. It refuses a control plane's materials on a worker, and a kubelet
   certificate for another node.
   { data-lit="chalkctl f-deliver" data-set="materials=written" data-text="chalkctl-note='chalkctl config apply: materials' materials-note='ca, kubeletServingCA, kubeletClient'" }
6. The fact `materials` changed, so the effect `k8s-materials` is due. chalkd restarts
   `k8s-prepare.service` and `kubelet.service`. The effect sets `start`, so a unit that does not
   run is started. The grant of `k8s-prepare.service` names seven materials, and the unit gets
   the three the node holds, as credentials such as `material_ca.cert.pem`.
   { data-lit="f-grant" data-set="prepare=active" data-text="prepare-note='restarted by the effect'" }
7. `k8s-prepare` checks that its inputs belong together: the materials are a worker's as
   `cluster.json` says, and the certificate names `w1` as `node.json` does. It picks the node's
   address, puts the client certificate into `/var/lib/kubelet/pki`, and writes `ca.crt`,
   `config.json` and `flags` to `/run/k8s/kubelet`. The kubeconfig comes last, and then the
   marker `/run/k8s/prepared`.
   { data-lit="f-output f-write" data-set="prepare=trusted run=written" data-text="prepare-note='done' run-note='kubelet/, node-ip, vxlan'" }
8. Both conditions of `kubelet.service` hold now. It starts the image's kubelet with `--config`
   and `--kubeconfig` from `/run/k8s/kubelet`, and with `$KUBELET_ARGS` from `flags`:
   `--hostname-override=w1`, the picked `--node-ip`, and the labels and taints of the `Node`
   document. The kubelet reaches containerd at `/run/containerd/containerd.sock`.
   { data-lit="f-start f-cri containerd" data-set="kubelet=active" data-text="kubelet-note='runs as w1'" }
9. The kubelet connects to the endpoint of its kubeconfig with the client certificate and
   registers the Node `w1`. Its labels and taints apply at this moment only, which is why change
   rules fix them from here on. The status reads `kubernetes: worker, joined`, and
   `node ready: True` once flannel runs on the node.
   { data-lit="f-register" data-set="apiserver=active" data-text="api-note='Node w1 is registered' containerd-note='runs the pods of w1'" }

</div>

A control plane takes the same steps with more in step 7. `k8s-prepare` issues the control
plane's certificates into `/run/k8s/pki`, issues the kubelet's client certificate itself from the
key of `ca`, and creates `/run/k8s/manifests`, which the kubelet reads as its static pods. The
directory stays empty until the node is bootstrapped or has joined, which
[Bringing up a control plane](bringing-up-a-control-plane.md) follows.
[Certificates and kubeconfigs](certificates-and-kubeconfigs.md) covers the materials, and
[Addresses, the VIP and pod traffic](addresses-the-vip-and-pod-traffic.md) the address a node
picks. The pipeline around the steps is the one of
[A delivery from end to end](https://chalkos.dev/how-it-works/course/a-delivery-from-end-to-end/)
in the chalkos course.

## Read

Read these sections of [Kubernetes on a node](../overview.md) in this order. They take about 20
minutes. Each one comes with something to look for.

1. [The image fixes the kubelet, the config names the other images](../overview.md#the-image-fixes-the-kubelet-the-config-names-the-other-images),
   2 minutes. Look for the two flavor facts, and for the refusal that uses one of them.
2. [The type of a node decides what runs](../overview.md#the-type-of-a-node-decides-what-runs),
   2 minutes. Look for what a node runs whose config holds neither a `Node` nor a `Cluster`.
3. [The materials and their grants decide what each unit reads](../overview.md#the-materials-and-their-grants-decide-what-each-unit-reads),
   3 minutes. Look for why chalkd restarts a granted unit, and for when the delivery check answers
   `RETRY`.
4. [Seven kinds of document describe the cluster](../overview.md#seven-kinds-of-document-describe-the-cluster)
   and [The output k8s-cluster renders the node's cluster](../overview.md#the-output-k8s-cluster-renders-the-nodes-cluster),
   4 minutes. Look for the two fields of a `Cluster` without a default, and for the two versions
   in `cluster.json`.
5. [Some settings are fixed once a node holds materials](../overview.md#some-settings-are-fixed-once-a-node-holds-materials),
   2 minutes. Look for the two reasons a setting is fixed, and for what replaces the config in
   the second case.
6. [k8s-prepare readies the node before its kubelet starts](../overview.md#k8s-prepare-readies-the-node-before-its-kubelet-starts),
   4 minutes. Look for what is the same in the kubelet's configuration on every node, and for
   where the rest goes.
7. [containerd pulls through the mirrors of the node](../overview.md#containerd-pulls-through-the-mirrors-of-the-node),
   3 minutes. Look for the unit that swaps a directory with one rename, and for why.

## In the code

The whole output is one declaration. `inputs` names the kinds the renderer gets, `render` is the
command chalkd runs in the renderers' sandbox, and `check` runs on the rendered files:

```nix title="modules/k8s/cluster.nix"
--8<-- "modules/k8s/cluster.nix:output"
```

What starts the kubelet is a condition on two files. The output writes one and `k8s-prepare`
the other:

```nix title="modules/k8s/node.nix"
--8<-- "modules/k8s/node.nix:kubelet-condition"
```

A test states what a node without materials is left with. It calls the materials of a node its
share, and `testNode` builds a node's files in a temporary directory:

```go title="pkg/kubernetes/node/node_test.go"
--8<-- "pkg/kubernetes/node/node_test.go:without-share"
```

Each part has a module that declares it and a Go package that does the work:

| Part | Declared in | Go code |
| --- | --- | --- |
| The seven kinds and their rules | `modules/k8s/kinds.nix`, `registry.nix`, `bgp-kinds.nix` | none: the build makes schemas of them |
| The output `k8s-cluster` | `modules/k8s/cluster.nix` | `pkg/kubernetes/render/cluster.go`, `pkg/kubernetes/translate` |
| `cluster.json` and `node.json` | none | `pkg/kubernetes/cluster.go`, `pkg/kubernetes/node.go` |
| The materials and their shares | `modules/k8s/secrets.nix` | `pkg/kubernetes/pki/secrets.go` |
| `k8s-prepare`, the kubelet and their effects | `modules/k8s/node.nix` | `pkg/kubernetes/node/prepare.go`, `kubelet.go`, `credentials.go` |
| containerd and the units for its config | `modules/k8s/containerd.nix`, `registries.nix` | `pkg/kubernetes/units` |
| The delivery check | `modules/k8s/hooks.nix` | `pkg/hooks/hooks.go` |

`cmd/chalkos-k8s/main.go` lists every subcommand that the units and the output run.
[A flavor's anatomy](a-flavors-anatomy.md) names the extension point behind each row.

## Check yourself

Answer each question before you open it.

??? question "The config of a worker holds a `Node` document and no `Cluster` document. The operator applies it. What runs on the node afterwards?"

    What ran before. The renderer of `k8s-cluster` fails with a message that ends
    `no Cluster: the config of a node whose image runs Kubernetes holds one Cluster document`, so
    the node refuses the delivery and keeps its config. A config with neither document is
    accepted: the renderer writes no file and the check passes. Without `cluster.json`,
    `k8s-prepare` has nothing to prepare and the kubelet does not start. The status then reads
    `kubernetes: no cluster: the node's config gives none for this image`.

??? question "A node was installed an hour ago. `k8s-prepare.service` is active, `/run/k8s/prepared` exists, and no kubelet runs. Has something failed?"

    No. The node holds no materials yet. `k8s-prepare` treats that as nothing to prepare: it
    removes the kubelet's directory, returns without an error and writes the marker. A failure
    looks different: `/run/k8s/prepare.error` holds the reason, the marker is missing, and the
    status reads `preparation failed:` with the reason. `k8s-prepare.service` is one of the
    image's health units, so the boot of a node that only waits for materials, or that is in no
    cluster, must leave it active.

??? question "An operator changes `spec.type` of `w1` from `worker` to `controlplane` and applies the config. What happens, and what if `w1` had never received materials?"

    The delivery is refused. A change rule of the `Node` kind reads the core fact `materials`,
    sees that the node holds the certificate of `ca` without its key, and answers that a node
    keeps its type once it holds Kubernetes materials. Without materials the rule passes: the
    output renders `kind` as `controlplane`, and the materials chalkctl then cuts for the node
    are a control plane's. Two more parts hold the pair together. `check-delivery` refuses
    materials of the other type, and `k8s-prepare` fails with
    `the node's materials are a worker's, but its config gives it the type controlplane`.

??? question "A delivery removes the `Node` and `Cluster` documents of a node whose kubelet runs. `/run/k8s/kubelet/kubeconfig` is still there. Does the kubelet keep running?"

    No. The output renders no file now, so its files changed and the effect `k8s-node` restarts
    `k8s-prepare.service` and `kubelet.service`. `k8s-prepare` finds no `cluster.json`, removes
    the kubelet's directory and marks the node as prepared, so the kubelet's condition fails.
    The condition names `cluster.json` as well as the kubeconfig because systemd restarts a
    kubelet that exits. Between the new output and the end of the preparation the kubeconfig
    still exists, and the missing `cluster.json` keeps the kubelet from starting again.

??? question "A worker has run for a month. Its operator adds a label to its `Node` document. Why is that refused, when the label would only be one more flag?"

    Because the flag would change nothing. The label goes into `--node-labels` of
    `$KUBELET_ARGS`, and the kubelet applies that flag only when it registers the node. A config
    that names a label the Node object lacks would describe a state the node never reaches. The
    change rule refuses the delivery on a node that holds materials, and its message sends the
    operator to `kubectl label`.

## Homework

Each exercise stands alone and needs a checkout of chalkos-k8s and Nix. None needs a virtual
machine.

### Observe: what a preparation leaves

About 15 minutes. No command prints the files of a preparation without a node, so a test does.
`testNode` in `pkg/kubernetes/node/node_test.go` builds a node's files in a temporary directory:
the two files of the output, and the materials as credentials. Save this file as
`pkg/kubernetes/node/own_test.go`:

```go
package node

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
)

// TestOwnPrepare prints what a preparation leaves in the run directory of three nodes.
func TestOwnPrepare(t *testing.T) {
	k := secrets(t)
	nodes := []struct {
		what string
		s    State
	}{
		{"a worker without materials", testNode(t, kubernetes.KindWorker, "w1", nil)},
		{"a worker", testNode(t, kubernetes.KindWorker, "w1", k)},
		{"a control plane", testNode(t, kubernetes.KindControlPlane, "cp1", k)},
	}
	for _, n := range nodes {
		t.Logf("%s: Prepare returns %v", n.what, n.s.Prepare(now, picked, nil))
		_ = filepath.WalkDir(n.s.RunDir, func(path string, d fs.DirEntry, _ error) error {
			rel, _ := filepath.Rel(n.s.RunDir, path)
			switch {
			case d.IsDir() && rel == "pki":
				files, _ := os.ReadDir(path)
				t.Logf("  pki/ with %d files", len(files))
				return fs.SkipDir
			case d.IsDir() && rel != ".":
				t.Logf("  %s/", rel)
			case !d.IsDir():
				t.Logf("  %s", rel)
			}
			return nil
		})
		flags, _ := os.ReadFile(filepath.Join(n.s.KubeletDir(), "flags"))
		t.Logf("  flags: %s", flags)
	}
}
```

Write down, before you run it: which files each of the three nodes has below `/run/k8s`, whether
the control plane has static pods, and in which flag the two nodes with a kubelet differ. Then
run the test, and delete the file afterwards:

```sh
nix develop --command go test ./pkg/kubernetes/node -run TestOwnPrepare -v
```

??? success "What the test prints"

    ```text
    === RUN   TestOwnPrepare
    2026/12/23 14:23:55 the node has no Kubernetes materials; deliver them with chalkctl install or chalkctl config apply --materials
        own_test.go:24: a worker without materials: Prepare returns <nil>
        own_test.go:35:   .pki.lock
        own_test.go:35:   prepared
        own_test.go:40:   flags:
        own_test.go:24: a worker: Prepare returns <nil>
        own_test.go:35:   .pki.lock
        own_test.go:33:   kubelet/
        own_test.go:35:   kubelet/ca.crt
        own_test.go:35:   kubelet/config.json
        own_test.go:35:   kubelet/flags
        own_test.go:35:   kubelet/kubeconfig
        own_test.go:35:   node-ip
        own_test.go:35:   prepared
        own_test.go:35:   vxlan
        own_test.go:40:   flags: KUBELET_ARGS=--hostname-override=w1 --node-ip=192.168.100.11 --node-labels=disk=ssd,zone=a
        own_test.go:24: a control plane: Prepare returns <nil>
        own_test.go:35:   .pki.lock
        own_test.go:33:   kubelet/
        own_test.go:35:   kubelet/ca.crt
        own_test.go:35:   kubelet/config.json
        own_test.go:35:   kubelet/flags
        own_test.go:35:   kubelet/kubeconfig
        own_test.go:33:   manifests/
        own_test.go:35:   node-ip
        own_test.go:30:   pki/ with 22 files
        own_test.go:35:   prepared
        own_test.go:35:   vxlan
        own_test.go:40:   flags: KUBELET_ARGS=--hostname-override=cp1 --node-ip=192.168.100.11 --node-labels=disk=ssd,zone=a --register-with-taints=node-role.kubernetes.io/control-plane:NoSchedule
    --- PASS: TestOwnPrepare (0.01s)
    ```

    All three preparations succeed. The node without materials has the marker and no file for a
    kubelet. The control plane has its certificates and an empty `manifests`: it holds materials
    and is not bootstrapped, so it renders no static pod. Its kubelet registers with the
    control-plane taint, which is the one flag the type adds. `.pki.lock` is the lock that keeps
    a preparation and a renewal of the control plane's certificates apart.

### Read: follow one preparation

About 25 minutes. Read `Prepare`, `prepare` and `load` in `pkg/kubernetes/node/prepare.go`, and
answer:

1. What does a preparation remove before it reads its inputs, and what would a reader of the
   node's state conclude otherwise?
2. Which two checks tie the materials to the output?
3. A control plane's share holds no `kubeletClient`. Where does its kubelet's client certificate
   come from?
4. What does a failed preparation leave on the node, and who reads it?

??? success "Answers"

    1. `Prepare` removes the marker `prepared` and `prepare.error`, and `prepare` removes
       `node-ip` and `vxlan`. While a preparation runs, the node therefore counts as not
       prepared, and an attempt that fails leaves no address from the attempt before it.
    2. `check` compares the type the materials are for with `kind` of `cluster.json`. On a
       worker it also compares the node in the kubelet certificate with the name in `node.json`.
    3. From the preparation itself. On a control plane, `prepare` calls `IssueKubeletClient`
       with the key of `ca` and the node's name.
    4. `Prepare` removes the kubelet's directory, the static pods, the certificates, `node-ip`
       and `vxlan`, and runs the firewall step again so that no VXLAN rule outlives the address.
       It writes the error to `prepare.error`. The agent reads the file for the node's status,
       and the hint of the effects `k8s-node` and `k8s-materials` shows it in the error of a
       delivery.

### Change: a test for a second preparation

About 30 minutes. `TestPrepareRefusesMismatchedShare` prepares a fresh worker with the materials
of another node and looks at the error alone. No test does so on a worker whose kubelet already
has its files. Write `TestPrepareForAnotherNode` in `pkg/kubernetes/node/node_test.go`. It
prepares the worker `w1`, grants it the materials of `w2` and prepares it again. Assert that the
second preparation fails, which files are gone, and what the node's status will say. This must
pass:

```sh
nix develop --command go test ./pkg/kubernetes/node -run TestPrepareForAnotherNode -v
```

??? note "A hint for the fixtures"

    `writeMaterials` replaces the credentials of a node that `testNode` built. `exists` tests a
    path, and `PreparationError` returns what the status shows after `preparation failed:`.

??? success "One solution"

    ```go
    // A worker that is granted another node's materials keeps no kubelet files, and its status
    // names both nodes.
    func TestPrepareForAnotherNode(t *testing.T) {
    	k := secrets(t)
    	s := testNode(t, kubernetes.KindWorker, "w1", k)
    	if err := s.Prepare(now, picked, nil); err != nil {
    		t.Fatal(err)
    	}
    	if !exists(s.Kubeconfig()) {
    		t.Fatal("the first preparation wrote no kubeconfig")
    	}
    	writeMaterials(t, s, k, kubernetes.KindWorker, "w2", now)
    	if err := s.Prepare(now, picked, nil); err == nil {
    		t.Fatal("prepared w1 with the materials of w2")
    	}
    	for _, path := range []string{s.KubeletDir(), s.NodeIP(), s.PreparedMarker()} {
    		if exists(path) {
    			t.Errorf("%s outlived the failed preparation", path)
    		}
    	}
    	reason, err := s.PreparationError()
    	if err != nil || reason != "the node's kubelet certificate is for node w2, not w1" {
    		t.Errorf("reason = %q, %v", reason, err)
    	}
    	t.Log(reason)
    }
    ```

    ```text
    === RUN   TestPrepareForAnotherNode
        node_test.go:…: the node's kubelet certificate is for node w2, not w1
    --- PASS: TestPrepareForAnotherNode (0.00s)
    ```

    The line number depends on where you put the test. The kubelet's directory is gone, so the
    kubelet's condition fails at its next start, and the node leaves no half of two identities
    behind. On a real node the delivery would not get this far: `check-delivery` refuses a worker's
    kubelet certificate for another node before chalkd stores the materials.

## Next

[Bringing up a control plane](bringing-up-a-control-plane.md) starts where step 7 ends on a
control plane: the certificates are issued, `/run/k8s/manifests` is empty, and the node waits for
a bootstrap or a join.

To go deeper from here:

- [The cluster registry and the air gap](the-cluster-registry-and-the-air-gap.md) is the deep
  dive after this chapter. It follows a pull through the mirrors that step 3 wrote.
- [Kinds](../../reference/kinds.md) lists every field of the seven kinds.
- [Bring up a cluster](../../k8s/bootstrap.md) is the operator's side of steps 4 to 9.
