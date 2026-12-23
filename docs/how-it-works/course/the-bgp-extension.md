---
title: "The BGP extension"
description: "A deep dive of the course: how a node announces addresses with chalkos-router's FRR, and how an image replaces the flavor's BGP"
---

# The BGP extension

A deep dive of [the course](../index.md#the-course), to read after chapter 5. It takes about 50
minutes: 15 for this page and 35 for its readings. The homework is optional.

## The problem

[Chapter 5](addresses-the-vip-and-pod-traffic.md) leaves two addresses to the network around the
cluster. A node's address may sit on a dummy interface, which no neighbour finds by itself. A
routed VIP moves between control planes, and its holder announces nothing on a link. Both need a
routing protocol: the node tells a router which addresses it holds, and takes a default route
back.

A routing daemon of the flavor's own would need its own way to check a config, to pass a
password and to reload without dropping sessions. chalkos-router has all of that for FRR, so the
flavor reuses the router's module.

Some networks need another daemon, or a policy the flavor does not offer. An image must then
replace the flavor's BGP whole, with the
[extension points](https://chalkos.dev/how-it-works/course/extension-points-and-flavors/) the
flavor itself uses.

## The picture

Five ideas explain the flavor's BGP:

- The flavor reuses a module. `flake.nix` imports `chalkos-router.nixosModules.frr` into
  `nixosModules.k8s`. That module runs FRR's daemons, fills in the passwords and reloads. The
  flavor adds two kinds and a renderer.
- A node announces what its interfaces hold. The `BGPSpeaker` names export interfaces, and FRR
  announces their connected routes. An address that appears on such an interface is announced,
  and one that leaves is withdrawn. No pod range and no service address is announced.
- A node is no transit. Each peer's outbound filter passes only the routes the node originates.
  Its inbound filter passes default routes, or nothing.
- A marker decides whether FRR runs. The renderer writes the empty file `speaker` only when the
  config holds a `BGPSpeaker`, and `frr.service` starts only while the file exists.
- A delivery reloads, and a reboot ends the sessions. A reload applies the difference and keeps
  the sessions it leaves alone. Nothing holds a node's sessions around a reboot.

The figure shows `node1` of the home lab, a control plane with two ports to one router. Step
through a delivery that brings its first `BGPSpeaker`, and through what its sessions carry
afterwards.

<figure class="course-figure" id="fig-session">
--8<-- "docs/how-it-works/course/figures/bgp-session.svg"
<figcaption>A control plane, its FRR and its two sessions with a router.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-session" markdown>

1. A delivery brings the `BGPSpeaker`, two `BGPPeer` documents and the `Secret` with their
   password. chalkd checks them against the schemas and the rules of the kinds. Each interface
   they name needs a `Network` document, and a peer needs a speaker.
   { data-lit="speaker-doc peer-doc" }
2. The output `k8s-frr` renders. `chalkos-k8s render frr` writes `frr.conf` and, because the
   config holds a `BGPSpeaker`, the empty file `speaker`. vtysh parses `frr.conf` without running
   it. The file names the password's credential and never holds its value.
   { data-lit="output f-render" data-set="conf=written marker=written" }
3. The speaker is new, so the effect `k8s-bgp-speaker` restarts `frr.service`. The unit's
   condition finds the marker, so the unit starts. It writes `/run/frr/frr.conf` with the
   password filled in, and the daemons start.
   { data-lit="f-start" data-set="frr=active bgpd=active zebra=active bfdd=active" }
4. bgpd dials each neighbour through the port its peer names. The node's firewall accepts no BGP
   connection, so the node opens every session. bgpd repeats a failed attempt every 10 seconds.
   Both sessions reach `Established`, and bfdd watches each one.
   { data-lit="r-bgpd r-a r-b" data-set="s-a=active s-b=active port-a=active port-b=active" data-text="a-state='Established, BFD up' b-state='Established, BFD up'" }
5. bgpd announces the connected routes of `node0`, the export interface. For now that is the
   node's address. The router can reach `node1` through either port.
   { data-lit="node0 addr-node r-routes" data-set="r-node=active" data-text="r-count='1 prefix'" }
6. The router sends its default route. The inbound route-map passes default routes alone. zebra
   installs the route with a next hop for each session, and with the node's address as its
   source. `node1` then reaches the other nodes from the address its certificates name.
   { data-lit="zebra r-bgpd" data-set="kernel=active" data-text="default-via='through fabric-a and fabric-b' default-src='source fdc8:a1b2:c3d4:ff::11'" }
7. `node1` wins the VIP election, and `k8s-vip` adds the VIP to `node0`. zebra sees a new
   connected route, and bgpd announces it. No delivery and no reload take part.
   { data-lit="node0 r-routes" data-set="addr-vip=active r-vip=active" data-text="r-count='2 prefixes'" }
8. Another control plane takes the VIP over, as the `vip-release` hook asks before `node1` reboots
   for an upgrade. `k8s-vip` removes the address, and bgpd withdraws the route. The new holder's
   FRR announces it.
   { data-lit="node0 r-routes" data-set="addr-vip=absent r-vip=absent" data-text="r-count='1 prefix'" }
9. The cable of `fabric-b` fails. bfdd ends the session within about a second. The default route
   keeps one next hop, and the router keeps its route to the node through `fabric-a`.
   { data-lit="bfdd kernel" data-set="s-b=absent port-b=bad" data-text="b-state='down, bgpd dials again' default-via='through fabric-a'" }

</div>

### What an upgrade does to the sessions

Three events touch a node's sessions, and each does less than the next:

- A delivery that changes a `BGPSpeaker`, a `BGPPeer` or a password makes the effect `k8s-frr`
  due. It reloads `frr.service`, which fills in the passwords again and runs
  `chalkos-router-frr reload`. That program applies the difference between the new config and
  the one FRR runs, so a session the change leaves alone stays up.
- A delivery that adds the node's first `BGPSpeaker`, or removes it, makes `k8s-bgp-speaker` due
  as well, which restarts the unit. With the marker the restart starts FRR. Without it FRR
  stops, and every session ends.
- An upgrade reboots the node. Its reboot phase drains the node first, and step 8 moves the VIP
  away. The reboot stops FRR, the sessions end, and each peer drops the node's routes. At boot
  `frr.service` starts before `chalkos-node-addresses.target`, which `k8s-prepare` waits for.

A chalkos-router router asks its peers to move to other paths before it reboots. The descriptor
of the k8s flavor has no such step.

### How a session and its routes are checked

Four checks hold the mechanism, each closer to a real network than the one before:

| Check | Needs | Proves |
| --- | --- | --- |
| The renderer's Go tests | Go | The text of `frr.conf` and of BFD's firewall table. |
| The image tests | The Nix sandbox | The golden files, vtysh's parse of each `frr.conf`, the refusals and the due effects. |
| The VM check `vm:bgp` | One VM | FRR on both ends: the session, the default route and its source, the announced address, and the route's end with the link. |
| The end-to-end test `e2e:bgp` | Two VMs | A k8s node and a chalkos-router router: the status of both and the routes each learns. |

On a node, the status hook asks FRR through vtysh and adds a `bgp:` block to `chalkctl status`,
a problem while a session is not established. The diagnostics `bgp-summary`, `bgp-neighbor`,
`bgp-route` and `bfd-peers` come with the router's module.

### How an image extends the flavor's BGP

The flavor builds its BGP from the same parts an extension has. An image can therefore swap it.
`chalkos.k8s.bgp.enable = false` takes the flavor's kinds, outputs, effects, diagnostics and FRR
out of the image. `examples/bgp-extension` then adds bird with parts of its own. Choose a part to
see what it adds, and what the flavor has in its place.

<figure class="course-figure" id="fig-extension">
--8<-- "docs/how-it-works/course/figures/bgp-extension.svg"
<figcaption>The parts of the example's extension. The first row is the path of a delivery.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-extension" markdown>

The image { data-part="image" }
:   Three modules make `node-bird-metal`: the flavor's module, one line that sets
    `chalkos.k8s.bgp.enable` to `false`, and the extension. With the option off, a node refuses
    `BGPSpeaker` and `BGPPeer`, and the image has no outputs `k8s-frr` and `k8s-bfd`, no FRR and
    none of its diagnostics. The rest of the flavor stays. A routed VIP needs a routing daemon
    on every control plane, and `k8s-vip` does not care which one announces the address.

Kinds { data-part="kinds" data-lit="f-validate" }
:   `Speaker` and `Peer`, in the group `bgp.example.org`. The type of each field limits what can
    reach `bird.conf`: an address, a number, an interface name without globs. A rule keeps a
    `Peer`'s AS number, with the message "the AS number stays 65000; add a Peer of another name
    for 65002". The flavor declares `BGPSpeaker` and `BGPPeer` in `bgp-kinds.nix` the same way.

Validator { data-part="validator" data-lit="kinds f-validate f-render" }
:   `bgp-peers` is a jq program that reads the `Peer`, `Speaker` and `Network` documents. It
    refuses an interface that no `Network` document names, and a `Peer` without a `Speaker`. The
    flavor makes the same two checks without a validator: the rules of its kinds are CEL
    expressions that read the delivered config.

Output { data-part="output" data-lit="f-render f-due f-file" }
:   `bird-conf` renders `bird.conf` from a template, where the flavor's `k8s-frr` runs a Go
    program. Its check parses the file with `bird -p`, as the flavor's check parses `frr.conf`
    with vtysh. The file names each password's credential, which exists on a node alone, so the
    check defines those constants before it includes the file.

Effect { data-part="effect" data-lit="f-due f-reload unit" }
:   `chalkosLib.reloadOn` reloads `bird.service` when the files of `bird-conf` change, or when a
    `Secret` value its documents refer to changes. `birdc configure` reads the config again and
    keeps the sessions. One effect is enough. bird runs on every node of the image, with or
    without a `Speaker`, so nothing starts or stops it as `k8s-bgp-speaker` does for FRR.

Credentials { data-part="credentials" data-lit="f-cred unit" }
:   `systemd.services.bird.chalkos.kinds = [ "Peer" ]` gives the unit the `Secret` values that
    the `Peer` documents refer to, as credentials. bird cannot read a password from a file, so
    `bird-credentials`, a small compiled program, writes them as constants before bird starts and
    before each reload. The flavor needs no such program, because the router's module fills in
    FRR's placeholders.

bird.service { data-part="unit" data-lit="f-file f-reload f-cred f-ask" }
:   The `services.bird` module of nixpkgs runs bird. The extension replaces that module's sandbox
    with `chalkosLib.sandbox.hardened`, widened by the capabilities and socket families bird
    needs. The unit's config includes the constants and the output's `bird.conf`. The module's
    own check of the config is off, because the file does not exist when the image is built.

Network settings { data-part="network" }
:   Two settings outside bird. networkd stops removing the routes it did not configure, which
    would take bird's default route away. The firewall opens UDP port 3784 for BFD. The router's
    module makes the first setting for FRR. The flavor is stricter about the second: its output
    `k8s-bfd` marks the BFD packets of the configured peers, and the firewall accepts that mark
    alone.

Diagnostic { data-part="diagnostic" data-lit="f-ask unit" }
:   `bird-protocols` runs `birdc -r show protocols` for the reader role, in bird's group. A node
    has no login, so this is how an operator reads bird's sessions. The example has no status
    hook, so `chalkctl status` shows no `bgp:` block on this image.

Tests { data-part="tests" data-lit="kinds validator output effect f-validate f-render f-due" }
:   Each test delivers a config to the image's validators, renderers and checks in the Nix
    sandbox. `bgp-fabric` compares `bird.conf` with a golden file. `bgp-new-password` changes a
    password alone, and expects the same file and the effect `bird`. The others expect refusals,
    message for message. `bgp-tests.nix` tests the flavor's BGP the same way.

</div>

## Read

Read these sections in this order. They take about 35 minutes. Each one comes with something to
look for.

1. [A routing daemon can provide the node's addresses](../networking.md#a-routing-daemon-can-provide-the-nodes-addresses)
   and [BGP runs on chalkos-router's FRR](../networking.md#bgp-runs-on-chalkos-routers-frr), 4
   minutes. Look for the target FRR is ordered before, and for how an IPv6 VIP is announced
   although it is deprecated.
2. [Declare the node's speaker](../../k8s/bgp.md#declare-the-nodes-speaker) and
   [Add the peers](../../k8s/bgp.md#add-the-peers), 4 minutes. Look for the three forms of a
   peer, and for which of them carry IPv4 routes.
3. [Take the default route from the peers](../../k8s/bgp.md#take-the-default-route-from-the-peers)
   and [Announce the VIP](../../k8s/bgp.md#announce-the-vip), 5 minutes. Look for when zebra
   leaves BGP's default route unused, and for what a failover of the VIP waits for.
4. [Change the speaker on a running node](../../k8s/bgp.md#change-the-speaker-on-a-running-node)
   and [Limits](../../k8s/bgp.md#limits), 4 minutes. Look for the lines of a dry run that name
   the effect, and for why the node opens every session.
5. [A delivery reloads FRR](https://router.chalkos.dev/how-it-works/bgp/#a-delivery-reloads-frr)
   and
   [systemd runs FRR's daemons](https://router.chalkos.dev/how-it-works/bgp/#systemd-runs-frrs-daemons),
   4 minutes. Look for when a reload fails a delivery, and for what replaces FRR's watchfrr.
6. [Write a BGP extension](../../extend/bgp-extension.md), from
   [Declare the kinds](../../extend/bgp-extension.md#declare-the-kinds) to
   [Run every test](../../extend/bgp-extension.md#run-every-test), 14 minutes without typing the
   steps. Look for the build that fails on a mistake, part by part, and for what a test of a
   change holds.

## In the code

The reuse is one import and one attribute set. `chalkos.router.frr` is the option of the router's
module. Each value the flavor gives it comes from the flavor's renderer or from its output:

```nix title="modules/k8s/bgp.nix"
--8<-- "modules/k8s/bgp.nix:frr"
```

| Part | File |
| --- | --- |
| The import of the router's module | `flake.nix`, at `nixosModules.k8s` |
| The option, the outputs and the effects | `modules/k8s/bgp.nix` |
| `BGPSpeaker`, `BGPPeer` and their rules | `modules/k8s/bgp-kinds.nix` |
| The renderer of `frr.conf` and `bfd.nft` | `pkg/kubernetes/render/frr.go` |
| The `bgp:` block of the status | `pkg/hooks/bgp.go` |
| The image tests and their golden files | `modules/k8s/bgp-tests.nix`, `modules/k8s/tests/bgp` |
| The VM check and the end-to-end test | `nix/checks/bgp`, `test/e2e/bgp_test.go` |
| FRR's units, its fill and its reload | chalkos-router: `modules/frr`, `pkg/frr` |
| The extension with bird | `examples/bgp-extension/extensions/bgp.nix` |

## Check yourself

Answer each question before you open it.

??? question "An operator adds a `BGPPeer` to a worker that has no `BGPSpeaker`. Which part refuses it, and what would happen without that part?"

    A rule of the kind refuses the delivery: "a node with BGPPeer documents needs a BGPSpeaker
    document, which gives FRR its AS number and router ID". The renderer never sees such a
    config. If it did, it would fail with an internal error that says chalkd checks the config
    before it renders. FRR does not start in either case, because no `speaker` marker exists.

??? question "A team changes the password of a session in the `Secret`. `frr.conf` stays the same, byte for byte. Does FRR get the new password?"

    Yes. An effect is due when its output's files change, or when a `Secret` value that the
    output's documents refer to changes. So `k8s-frr` reloads `frr.service`, and the reload fills
    the new value into `/run/frr/frr.conf`. The image test `k8s-bgp-new-password` holds exactly
    this: the same golden files, and the effect `k8s-frr`. The router needs the same password.
    While the two differ, the kernel drops the segments, and neither side logs a refused
    session.

??? question "A control plane adds the routed VIP to `vip0`, and its `BGPSpeaker` exports `node0` alone. The delivery is accepted. What does a client see?"

    No route to the VIP. The rule of `vip.interface` asks only that a control plane names an
    interface. `k8s-vip` adds the VIP to `vip0` while the node holds it. FRR redistributes
    connected routes through the route-map `export`, which matches `node0` alone, so the VIP is
    never announced. The API server answers at the node's address all the while.

??? question "A node's ports take a default route from router advertisements, and its peers send one over BGP. Which route does the kernel hold, and what does that cost?"

    The route of the advertisements. zebra installs BGP's default route only while the node has
    no other. Two things are lost. BFD no longer takes a failed port's next hop away within a
    second. The route also lacks the node's address as its source, so the node reaches etcd's
    peers from a port's address, which etcd refuses. The home lab therefore sets `useGateway` to
    `false` on its ports.

??? question "An upgrade reboots `node1`, which holds the VIP and runs two sessions. What does the router see, in order?"

    First the VIP's route moves: `vip-release` lets another control plane win the election while
    `node1` still answers, so `node1` withdraws the route and the new holder announces it. Then
    the reboot stops FRR, both sessions end, and the router drops the route to the node's
    address. After the boot the node dials again, and the router learns the address anew. The
    router gets no warning of the reboot, as it would from another router.

## Homework

Each exercise stands alone and needs a checkout of chalkos-k8s with Go, which `nix develop`
provides. None needs a virtual machine.

### Observe: render frr.conf by hand

About 10 minutes. A renderer is a program that reads the node's documents as JSON and writes
files to `$OUT`. Save this input as `/tmp/input.json`. It holds `node1`'s speaker and one of its
peers, with the defaults chalkd would fill in:

```json title="/tmp/input.json"
{
  "node": {"name": "node1"},
  "documents": {
    "Node": [{
      "apiVersion": "k8s.chalkos.dev/v1alpha1", "kind": "Node", "metadata": {"name": "default"},
      "spec": {"nodeIP": {"addresses": ["fdc8:a1b2:c3d4:ff::11"]}}
    }],
    "BGPSpeaker": [{
      "apiVersion": "k8s.chalkos.dev/v1alpha1", "kind": "BGPSpeaker", "metadata": {"name": "bgp"},
      "spec": {"asn": 65001, "routerID": "0.0.0.11", "export": {"interfaces": ["node0"]}}
    }],
    "BGPPeer": [{
      "apiVersion": "k8s.chalkos.dev/v1alpha1", "kind": "BGPPeer",
      "metadata": {"name": "router-fabric-a"},
      "spec": {
        "asn": 65000, "address": "fdc8:a1b2:c3d4:1::1", "interfaces": ["fabric-a"],
        "password": {"secretRef": {"name": "bgp", "key": "password"}},
        "bfd": true, "import": "default"
      }
    }]
  }
}
```

Write down, before you run anything: which files the renderer writes, what stands in the place of
the password, and which lines name `node0` and the node's address. Then write down what changes
for an input without documents. Run both:

```sh
out=$(mktemp -d)
OUT=$out go run ./cmd/chalkos-k8s render frr < /tmp/input.json
ls $out
grep -n 'password @\|set src\|node0\|announce out' $out/frr.conf

out=$(mktemp -d)
echo '{"node": {"name": "node1"}, "documents": {}}' | OUT=$out go run ./cmd/chalkos-k8s render frr
ls $out
grep -c 'router bgp' $out/frr.conf
```

??? success "What the renderer writes"

    ```text
    frr.conf
    speaker
    17: match interface node0
    29: set src fdc8:a1b2:c3d4:ff::11
    39: neighbor peer-router-fabric-a password @secret_bgp.password@
    52:  neighbor peer-router-fabric-a route-map announce out
    60:  neighbor peer-router-fabric-a route-map announce out
    frr.conf
    0
    ```

    The first run writes the marker beside the config. The password is a placeholder that names
    the `Secret` and its key, which `frr.service` replaces on the node. The export interface is a
    line of a route-map, and the node's address is the source of the routes BGP installs. The
    peer has its outbound filter once per address family. The second run writes no marker, and
    its `frr.conf` has no BGP instance. The image builds its fallback config from such an input.

### Read: the renderer beside a golden file

About 20 minutes. Read `kubernetesFRRConfig` in `pkg/kubernetes/render/frr.go` beside
`modules/k8s/tests/bgp/unnumbered/k8s-frr/frr.conf`, the file it renders from
`modules/k8s/tests/bgp/unnumbered.yaml`. Answer:

1. Which three lines keep the node from passing one peer's routes on to another?
2. The golden file has two `interface` blocks with `ipv6 nd ra-lifetime 0`. Why are they there,
   and when does the renderer write `no bgp ipv6-auto-ra` in their place?
3. Where does the router ID come from when `routerID` is null, and what guarantees that there is
   one?
4. Why does a peer with an address get `disable-connected-check`?

??? success "Answers"

    1. `bgp as-path access-list local seq 5 permit ^$` matches the empty AS path, which only the
       node's own routes have. The route-map `announce` matches that list. Each peer group has
       `route-map announce out` in each address family.
    2. An unnumbered session finds its neighbour through router advertisements, so bgpd sends
       them on those links. A lifetime of 0 keeps hosts on the link from taking the node as
       their default router. Without an unnumbered session the node needs no advertisements, and
       `no bgp ipv6-auto-ra` stops bgpd from sending any.
    3. `bgpRouterID` takes the first IPv4 address of the `Node`'s `nodeIP.addresses`, which is
       why `Node` is an input of the output. A rule of `BGPSpeaker` refuses a config that has
       neither, and tells the operator to give `routerID`.
    4. networkd can give an address from SLAAC or DHCP the flag `noprefixroute` and install the
       subnet route itself. zebra then sees a kernel route, not a connected one. Without the
       check, bgpd resolves the neighbour through that route. The session keeps its TTL of 1.
       The VM check builds this situation on purpose.

### Change: take the outbound filter away

About 15 minutes. In `kubernetesFRRConfig`, one `Fprintf` activates a peer in an address family
and gives it its two route-maps. Remove `\n  neighbor %s route-map announce out` and the last
argument from it. Write down, before you run the tests, which of the renderer's tests fail, and
which of the four checks above would notice. Then run the tests and undo the change:

```sh
go test ./pkg/kubernetes/render -run TestKubernetesFRR
git restore pkg/kubernetes/render/frr.go
```

??? note "A hint"

    Compare how `TestKubernetesFRRUnnumbered` and `TestKubernetesFRRAddresses` look at the
    rendered file.

??? success "What notices"

    ```text
    --- FAIL: TestKubernetesFRRUnnumbered (0.00s)
        frr_test.go:163: frr.conf:
    ...
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/render	0.007s
    FAIL
    ```

    One test fails. `TestKubernetesFRRUnnumbered` compares the whole file. The other tests look
    for chosen lines, and those lines are still there. The golden files of the image tests hold
    the removed line 13 times, so each test of a rendered config with a speaker would show it
    as a diff. The VM check and the end-to-end test each have one node and one router. With a
    single peer, neither can observe a route that passes from one peer to another. The text of
    `frr.conf` alone holds that property, which is a reason to compare a whole file somewhere.

## Next

- [Upgrades behind quorum](upgrades-behind-quorum.md) is chapter 6, with the reboot phase that
  `vip-release` belongs to.
- [Announce addresses with BGP](../../k8s/bgp.md) is the operator's guide, with the diagnostics
  and the refusals.
- [BGP on a router](https://router.chalkos.dev/how-it-works/bgp/) explains the other end of a
  session.
- [Write a BGP extension](../../extend/bgp-extension.md) builds the example step by step.
