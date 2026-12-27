---
title: "A flavor's anatomy"
description: "Chapter 1 of the course: what the k8s flavor puts on each extension point of chalkos, and why chalkd knows nothing of Kubernetes"
---

# A flavor's anatomy

Chapter 1 of [the course](../index.md#the-course). It takes about 40 minutes: 15 for
this page and 25 for its readings. The homework is optional.

## The problem

A Kubernetes node needs much that a plain node does not. Its config describes a cluster. It runs
a kubelet, and on a control plane etcd and an API server. A control plane holds the keys of four
CAs. An upgrade must not take etcd's quorum away, and a new control plane has to join etcd before
it counts.

chalkos runs all of this, and yet its programs do not change. The chalkd of a Kubernetes image is
the chalkd of a router image, and `go list -deps ./cmd/chalkd` in chalkos names no package of
Kubernetes. The stock chalkctl upgrades a cluster of either. Kubernetes therefore has to enter
through the extension points that
[Extension points and flavors](https://chalkos.dev/how-it-works/course/extension-points-and-flavors/),
the last chapter of the chalkos course, lists, and through nothing else.

This chapter takes the same ring of points and fills it in: what chalkos-k8s puts on each point,
and which file of the repository puts it there. The other six chapters each follow one mechanism
through these files.

## The picture

Five ideas carry the chapter.

- The flavor is a directory of NixOS modules and three programs. An image lists
  `chalkos-k8s.nixosModules.k8s` beside the base, and `modules/k8s/default.nix` names the flavor
  `k8s` and imports the other modules. `chalkos-k8s`, `chalkos-k8s-hooks` and
  `chalkos-k8s-registry` are Go programs that the modules put into the image.
- A module only sets options of the base, such as `chalkos.kinds`, `chalkos.outputs` and
  `chalkos.hooks`. The image's build turns them into files: schemas, a hook table, a descriptor.
  chalkd and the engine read those files. No code of the flavor is linked into either.
- The base calls, and the flavor answers. To chalkd a `Cluster` document is a document that
  fits a schema, `k8s-cluster` is a renderer that exits with 0 or with a message, and
  `etcd-quorum` is a hook that answers `OK`, `RETRY` or `DENIED`. What a quorum is, only the
  flavor's Go code knows.
- Knowledge of Kubernetes sits in three places: the programs, the CEL expressions of the rules,
  and the CEL expressions of the descriptor. Everything else is a name that the base passes on.
- The modules are split by concern and not by extension point. `node.nix` holds the kubelet's
  units, their effects and their health unit. `registry.nix` holds a whole feature: a kind, an
  output, a unit, an effect, hooks, operations and a diagnostic.

Choose a point to read what the flavor puts there and in which file. The file names are those of
`modules/k8s`. The bottom row holds the programs that the points name.

<figure class="course-figure" id="fig-anatomy">
--8<-- "docs/how-it-works/course/figures/anatomy-ring.svg"
<figcaption>The base of chalkos, its extension points, and what chalkos-k8s puts on each. A dotted frame groups the points one part of the base calls.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-anatomy" markdown>

Kinds { data-part="kinds" data-lit="pipeline f-pipeline" }
:   `kinds.nix` declares `Cluster`, `Node` and `Addon`, and `Flannel` on an image whose CNI is
    flannel. `registry.nix` adds `ClusterRegistry`, and `bgp.nix` adds `BGPSpeaker` and `BGPPeer`
    from `bgp-kinds.nix`. All are of the API group `k8s.chalkos.dev/v1alpha1`. `Addon` is
    `withheld`, because its objects may hold Secrets: only a unit that is granted the kind reads
    its documents. [Chapter 2](from-seven-kinds-to-a-running-kubelet.md) follows the seven kinds.

Rules and facts { data-part="rules" data-lit="kinds materials pipeline f-pipeline" }
:   The flavor declares no fact and no validator. Its rules, in `kinds.nix`, read the base's
    fact `materials`, which says what the node holds. A setting that the cluster was made for,
    such as `podCIDRs`, and a setting the kubelet applies only when it registers, such as
    `labels`, cannot change once the node holds Kubernetes materials. Another rule keeps the
    node's type.

Outputs { data-part="outputs" data-lit="kinds prog-k8s units pipeline f-pipeline" }
:   `cluster.nix` declares `k8s-cluster`. Its renderer is `chalkos-k8s render cluster` and its
    check is `chalkos-k8s check cluster`. The renderer reads three kinds of the flavor and four
    of the base, and writes `cluster.json` and `node.json` below
    `/run/chalkos/outputs/k8s-cluster`, which the flavor's units read. `registry.nix` adds
    `k8s-registry`, and `bgp.nix` adds `k8s-frr` and `k8s-bfd`.

Effects { data-part="effects" data-lit="outputs units pipeline f-pipeline" }
:   `node.nix` restarts `k8s-prepare.service` and `kubelet.service` when `k8s-cluster` changes
    (`k8s-node`) or when the node's materials change (`k8s-materials`). `agent.nix` restarts the
    agent and the VIP election for the same output (`k8s-agent`), and reloads the agent when the
    `Addon` documents change (`k8s-addons`). `containerd.nix`, `firewall.nix`, `registries.nix`,
    `registry.nix` and `bgp.nix` each declare the effects of their own units.

Units { data-part="units" data-lit="prog-k8s prog-registry materials effects" }
:   `node.nix` declares `k8s-prepare.service`, which runs `chalkos-k8s prepare`, and
    `kubelet.service`. `agent.nix` declares `k8s-agent.service` and `k8s-vip.service`, which run
    `chalkos-k8s agent` and `chalkos-k8s vip`. All but the kubelet run in the sandbox
    `chalkosLib.sandbox.hardened`, and each opens only what it needs: the agent no capability, the
    VIP election `CAP_NET_ADMIN` and `CAP_NET_RAW`, and `k8s-prepare` `CAP_NET_ADMIN` for the
    VXLAN rule. `chalkos.secrets.grantTo` gives `k8s-prepare`, the agent and the VIP election the
    Kubernetes materials. Smaller units write containerd's config, the registry settings and the
    control plane's ports.

Hooks { data-part="hooks" data-lit="prog-hooks chalkd f-hooks descriptor" }
:   `hooks.nix` declares thirty-one hooks, and `registry.nix` three more. Each names the same
    program, `chalkos-k8s-hooks`, and the role a caller needs: `reader`, `operator` or `admin`.
    Most hooks ask the agent on `/run/k8s/agent.sock` and pass its answer on. A hook runs as root
    without capabilities, in the sandbox `chalkosLib.sandbox.hardened`.
    [Chapter 7](the-agent-the-hooks-and-operations.md) follows a call.

Delivery check { data-part="delivery-check" data-lit="hooks prog-hooks materials chalkd f-hooks" }
:   `hooks.nix` names `check-delivery` as `chalkos.nodeHooks.deliveryCheck`. chalkd calls it
    before a delivery changes the node. It refuses materials of another type than the `Node`
    document gives the node, and a worker's kubelet certificate for another node. It answers
    `RETRY` while the agent adds the node's etcd member.

Boot health { data-part="health" data-lit="units hooks chalkd f-hooks" }
:   `chalkos.upgrade.healthUnits` names `k8s-prepare.service` in `node.nix` and
    `k8s-agent.service` and `k8s-vip.service` in `agent.nix`. The descriptor's `health.node`, in
    `orchestration.nix`, names the hook `node-health`, which asks the agent for the node's part in
    its cluster. Both are part of the health check that decides whether a boot keeps its image.

Diagnostics { data-part="diagnostics" data-lit="prog-registry chalkd f-hooks" }
:   `registry.nix` declares one, `k8s-registry`, which runs `chalkos-k8s-registry catalog` and
    lists the repositories the node serves. An image with BGP also carries the diagnostics of
    chalkos-router's FRR module, such as `bgp-summary`.

Status { data-part="status" data-lit="hooks prog-hooks descriptor chalkd f-hooks" }
:   The descriptor's `status.hook`, in `orchestration.nix`, names the hook `status`, whose facts
    are the Kubernetes section of `chalkctl status`. `status.columns` adds columns such as
    `APISERVER`. `chalkos.certificates`, in `agent.nix`, adds six certificates of a control
    plane to the node's status. Each is optional, because a worker has none of them.

Orchestration descriptor { data-part="descriptor" data-lit="engine f-read hooks" }
:   `orchestration.nix` sets `chalkos.orchestration`: three roles, the order of an upgrade, the
    gates and actions of seven phases, the cluster's health, and how a cluster comes up. Each
    step names a hook, the nodes that run it, and its arguments as CEL.
    [Chapter 3](bringing-up-a-control-plane.md) reads the bring-up, and
    [chapter 6](upgrades-behind-quorum.md) the upgrade.

Operations and rotations { data-part="operations" data-lit="descriptor hooks materials engine f-read" }
:   `operations.nix` declares `kubeconfig` and five operations on etcd, under the command names
    `k8s` and `kubernetes`. `registry.nix` adds three for the cluster registry. `rotations.nix`
    declares the rotations `cas`, `serviceAccountKey` and `encryptionKey`.
    [Chapter 4](certificates-and-kubeconfigs.md) names what each one replaces.

Materials { data-part="materials" data-lit="units engine f-read" }
:   `secrets.nix` declares four CAs (`ca`, `frontProxyCA`, `etcdCA`, `kubeletServingCA`), the
    service-account key, the encryption key and the leaf `kubeletClient`, a client certificate
    for a worker's kubelet. It also declares the shares: a control plane receives every key, and
    another node the certificates of two CAs and its own leaf.
    [Chapter 4](certificates-and-kubeconfigs.md) follows them.

Tests { data-part="tests" data-lit="kinds rules outputs descriptor hooks" }
:   `default.nix` makes a config test of each file in `examples`, with the golden files of
    `tests`, and of each case in `tests/refusals.json`. `bgp-tests.nix` and `registry-tests.nix`
    add the cases of their features. `orchestration.nix` declares the simulation `bring-up` over
    the scenarios of `sim`. `nix flake check` runs them for the newest KVM image.

chalkctl plugin { data-part="plugin" data-lit="engine descriptor operations" }
:   None. chalkctl reads the descriptor from the images that the cluster files name, so
    `chalkctl upgrade`, `chalkctl rotate` and `chalkctl k8s` need no code of the flavor.

The programs { data-part="prog-k8s" data-lit="prog-hooks prog-registry outputs units hooks diagnostics" }
:   `cmd/chalkos-k8s` is the renderer, the check and the command of most units: `render`,
    `check`, `prepare`, `controlplane`, `agent` and `vip` are subcommands of one program.
    `cmd/chalkos-k8s-hooks` serves every hook. `cmd/chalkos-k8s-registry` is the cluster
    registry. They import chalkos's Go packages, such as `pkg/hook` and `pkg/materials`. chalkos
    imports none of theirs.

Engine { data-part="engine" data-lit="f-read descriptor operations materials" }
:   The engine of chalkos, in chalkctl and the chalkos controller. It reads the three points of
    the top row from the image's files and calls the hooks they name. It acts on a hook's answer,
    such as `OK` or `RETRY`, and evaluates the descriptor's CEL over the facts the hooks return.

chalkd { data-part="chalkd" data-lit="f-hooks hooks delivery-check health diagnostics status" }
:   The same program in every image. It reads the flavor's name, `k8s`, from a file of the
    image, runs a hook when a caller with the hook's role asks, and hands each granted unit its
    materials. The image's flavor facts, the kubelet's release and the CNI, are a file too.

Config pipeline { data-part="pipeline" data-lit="f-pipeline kinds rules outputs effects units" }
:   The part of chalkd that checks a delivery and applies it. It runs the schemas of the seven
    kinds, their rules, the renderer of `k8s-cluster` and its check before anything changes, and
    the effects after.

</div>

Not everything of the flavor sits on a point. `containerd.nix`, `kernel.nix`, `host.nix` and
`firewall.nix` are mostly plain NixOS: packages, kernel modules, sysctls and firewall rules that
every Kubernetes node needs, whatever its config says. `features.nix` imports the optional parts,
each behind `chalkos.k8s.<feature>.enable`. [Chapter 5](addresses-the-vip-and-pod-traffic.md)
covers the firewall and the pod network.

## Read

These sections are the mechanism in full. Read them in this order.

1. [What a flavor is made of](https://chalkos.dev/build/write-a-flavor/#what-a-flavor-is-made-of)
   and
   [Write the hooks as clients of the service](https://chalkos.dev/build/write-a-flavor/#write-the-hooks-as-clients-of-the-service),
   5 minutes, on the chalkos site. Look for which part holds the state and the connections, and
   which stays a short process.
2. The introduction of [Kubernetes on a node](../overview.md) and
   [The flavor runs as units, an agent and hooks](../overview.md#the-flavor-runs-as-units-an-agent-and-hooks),
   6 minutes. Look for which programs chalkd starts, and which it never talks to.
3. [The materials and their grants decide what each unit reads](../overview.md#the-materials-and-their-grants-decide-what-each-unit-reads),
   3 minutes. Look for what the delivery check refuses, and when it only asks for a later try.
4. [Seven kinds of document describe the cluster](../overview.md#seven-kinds-of-document-describe-the-cluster),
   4 minutes. Look for the kinds of the base that the flavor reads beside its own.
5. [Some settings are fixed once a node holds materials](../overview.md#some-settings-are-fixed-once-a-node-holds-materials),
   2 minutes. Look for the two reasons a setting is fixed.
6. The introduction of [chalkctl k8s operations](../../reference/operations.md), 3 minutes. Look
   for where chalkctl finds the commands.

## In the code

The flavor's first statement to the base is its name, and the facts of the image that the
descriptor's expressions read as `node.image`:

```nix title="modules/k8s/default.nix"
--8<-- "modules/k8s/default.nix:flavor"
```

A hook is declared as a name, a program and a role. Every hook names the same program, and the
delivery check has no role, because chalkd calls it itself:

```nix title="modules/k8s/hooks.nix"
--8<-- "modules/k8s/hooks.nix:declared"
```

Each point has a module in `modules/k8s` and Go code that answers for it:

| Extension point | Declared in | Answered by |
| --- | --- | --- |
| Kinds and rules | `kinds.nix`, `registry.nix`, `bgp-kinds.nix` | the base, from the schemas and CEL |
| Outputs | `cluster.nix`, `registry.nix`, `bgp.nix` | `cmd/chalkos-k8s`, `pkg/kubernetes/render` |
| Effects and units | `node.nix`, `agent.nix`, `firewall.nix`, `containerd.nix`, `registries.nix` | `cmd/chalkos-k8s`, `pkg/agent`, `pkg/kubernetes` |
| Hooks and the delivery check | `hooks.nix`, `registry.nix` | `cmd/chalkos-k8s-hooks`, `pkg/hooks` |
| Boot health and status | `node.nix`, `agent.nix`, `orchestration.nix` | `pkg/hooks`, `pkg/agent` |
| The descriptor | `orchestration.nix` | `pkg/rollout`, through the hooks |
| Operations and rotations | `operations.nix`, `rotations.nix`, `registry.nix` | `pkg/hooks`, `pkg/agent` |
| Materials | `secrets.nix` | chalkctl and chalkd, from the declaration |
| Diagnostics | `registry.nix` | `cmd/chalkos-k8s-registry` |
| Tests | `default.nix`, `refusal-tests.nix`, `tests`, `sim` | chalkos's test tools |

## Check yourself

Answer each question before you open it.

??? question "A contributor wants an upgrade to wait until every Deployment is available before it takes the next node. Which files change, and which project needs a release?"

    A new hook answers the question: a handler in `pkg/hooks`, which asks the agent, and its
    declaration in `hooks.nix`. `orchestration.nix` names it as a gate of a phase. Only
    chalkos-k8s needs a release. chalkd runs the hook because the image's hook table names it,
    and chalkctl calls it because the image's descriptor names it. Neither learns what a
    Deployment is.

??? question "The stock chalkctl holds no Kubernetes code. What happens when an operator runs `chalkctl k8s etcd-members` against a cluster of router images?"

    The command does not exist there. chalkctl reads the operations and their command names from
    the descriptor of the images the cluster files name. The names `k8s` and `kubernetes` and the
    operation `etcd-members` come from `operations.nix`, so only a cluster whose images carry the
    k8s flavor has them.

??? question "A worker has joined its cluster. Its `Node` document gets a new label, and the config is delivered. Which part refuses it, and would the same delivery pass on a node that was installed a minute ago?"

    The config pipeline of chalkd refuses it, with a rule of `kinds.nix`:
    `facts.materials == null || self == oldSelf`. The rule reads the base's fact `materials`, so
    it holds on a node without materials, and the new label passes there. The flavor did not
    declare the fact. It only wrote the expression.

??? question "An `Addon` document may hold a Kubernetes Secret. Which programs on the node can read it?"

    The units that are granted the kind, which is `k8s-agent.service` alone. `kinds.nix` marks
    the kind `withheld`, and `agent.nix` lists it in the unit's `chalkos.kinds`. chalkd hands the
    documents to that unit as credentials, and the effect `k8s-addons` reloads the agent when
    they change. The output `k8s-cluster` does not list the kind among its inputs.

## Homework

Each exercise stands alone and needs a checkout of chalkos-k8s and Nix. None needs a virtual
machine. The second and third build the hooks program, which takes a few minutes the first time.

### Observe: what the image declares

About 10 minutes. `k8s-1-37-kvm` is an image of this repository with the base and the flavor.
Write down, before you run anything, which names you expect in each list and which of them the
base declares. Then evaluate the options. Nothing is built:

```sh
for option in kinds facts outputs effects hooks diagnostics; do
  nix eval --json .#nixosConfigurations.k8s-1-37-kvm.config.chalkos.$option \
    --apply builtins.attrNames
done
```

??? success "What the options hold"

    ```text
    ["Addon","BGPPeer","BGPSpeaker","Cluster","ClusterRegistry","Endpoint","Flannel","Host","Mirror","Node","Registry","Secret","SystemDisk","TimeSync","Volume"]
    ["disks","fallback","materials","recorded"]
    ["chrony","k8s-bfd","k8s-cluster","k8s-frr","k8s-registry","networkd"]
    ["chrony","chrony-dhcp","containerd-config","controlplane-ports","k8s-addons","k8s-agent","k8s-bgp-speaker","k8s-frr","k8s-materials","k8s-node","k8s-registry","links","networkd","registry-credentials","registry-mirrors"]
    ["api-servers","bootstrap","check-delivery","components-current","drain","encrypted-current","etcd-health","etcd-leave","etcd-members","etcd-move-leader","etcd-quorum","etcd-recover","etcd-remove-member","etcd-restart-lock","etcd-restart-release","etcd-restart-reserve","etcd-restart-unlock","facts","node-health","node-ready","plan","pods-trust-ca","reencrypt-secrets","registry-catalog","registry-delete","registry-gc","renew-kubelet-serving","restart-addons","revoke","status","token-secrets","tokens-current","uncordon","vip-release","vip-resume"]
    ["addresses","bfd-peers","bgp-neighbor","bgp-route","bgp-summary","dns-query","ip-rules","k8s-registry","links","neighbours","nft-ruleset","ping","route-get","routes","tcp-connect"]
    ```

    Seven of the fifteen kinds are the flavor's, and the other eight are the base's. All four
    facts are the base's: the flavor declares none. Every hook is the flavor's, because the base
    has none. Of the diagnostics the flavor declares `k8s-registry`. The four that start with
    `bfd` or `bgp` come from chalkos-router's FRR module, which the flavor imports for BGP, and
    the other ten are the base's.

### Read: the descriptor as the engine reads it

About 15 minutes. The image's build writes the descriptor and the hook table as JSON. Build the
two files and read one gate:

```sh
nix build .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalkosOrchestration
jq '.phases.beforeReboot.gates[0]' result/orchestration.json
jq -c '.hooks["etcd-quorum"] | {program, role, args: .schema.args.properties}' result/hooks.json
```

Then open `modules/k8s/orchestration.nix` and `pkg/rollout/quorum.go`, and answer:

1. Which words of the gate does the engine interpret, and which does it pass on?
2. Where is it decided how many voters a quorum needs?
3. What does chalkd need from `hooks.json` to run the hook?

??? success "Answers"

    ```text
    {
      "hook": "etcd-quorum",
      "on": {
        "anyOf": "role.coordinator && node.status.k8s.etcd.member && node.name != target.name"
      },
      "when": "role.coordinator",
      "args": {
        "node": "target.name",
        "reboot": "true"
      },
      "disruptive": {
        "when": "target.status.k8s.etcd.voter && cluster.nodes.filter(n, n.status.k8s.etcd.voter).size() < 3",
        "reason": "\"etcd loses its quorum while \" + target.name + \" reboots, and the cluster's API is down meanwhile\""
      }
    }
    ```

    The second command prints one line, in which the hash of the store path varies:

    ```text
    {"program":["/nix/store/80p7wgajs0lnzl6gdvwwwq5pp89rbgja-chalkos-k8s-hooks-0.15.2/bin/chalkos-k8s-hooks"],"role":"reader","args":{"node":{"type":"string"},"reboot":{"type":"boolean"}}}
    ```

    1. The engine interprets the keys, `hook`, `on`, `when`, `args` and `disruptive`, and
       evaluates their values as CEL. It passes on the hook's name and the arguments. `etcd`
       appears only inside expressions and names, which the flavor wrote.
    2. In `KeepsQuorum` of `pkg/rollout/quorum.go`, as `voters/2 + 1`. The hook's handler in
       `pkg/hooks/rollout.go` asks the agent for etcd's members and calls it.
    3. The program, the role a caller needs, the sandbox and the schema of the arguments. The
       table says nothing about what the hook does.

### Change: break the contract between the descriptor and a hook

About 15 minutes. In `modules/k8s/orchestration.nix`, find the gate `etcd-quorum` of the phase
`beforeReboot` and rename its argument `node` to `nodes`. Predict which program notices, and
when. Then build the descriptor again:

```sh
nix build .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalkosOrchestration
```

??? success "What the build says"

    The build fails, and its log ends:

    ```text
    chalkos.orchestration.phases.beforeReboot.gates[0]: hook etcd-quorum needs the argument "node"
    chalkos.orchestration.phases.beforeReboot.gates[0]: hook etcd-quorum takes no argument "nodes" (it takes: node, reboot)
    ```

    The image's build asks `chalkos-k8s-hooks` to describe its hooks and checks every call of
    the descriptor against the answer. A descriptor and a hook program that disagree never
    reach an image, so no node and no run meets the mistake. Undo the change.

With the argument restored, the image's simulations run the real engine over the same two files.
Build chalksim with the image's descriptor preset, and run the flavor's scenarios:

```sh
nix build .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalksim
./result/bin/chalksim run modules/k8s/sim
```

It prints `PASS`. The scenarios and the trails they expect are the files of `modules/k8s/sim`.

## Next

[Chapter 2](from-seven-kinds-to-a-running-kubelet.md) takes the left column of the figure and
follows a node's documents through the kinds, the rules and the output `k8s-cluster` to the files
its kubelet starts from.
