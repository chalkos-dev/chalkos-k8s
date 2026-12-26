---
title: "Addresses, the VIP and pod traffic"
description: "Chapter 5 of the course: how a node picks its addresses, how one control plane holds the VIP, and how flannel and the firewall carry pod traffic"
---

# Addresses, the VIP and pod traffic

Chapter 5 of [the course](../index.md#the-course). It takes about 45 minutes: 15 for
this page and 30 for its readings. The homework is optional.

## The problem

Kubernetes assumes that every node has one address the other nodes reach it at, and that the API
has one address that outlives every control plane. A machine offers neither. It has several
interfaces, some of its addresses arrive late from DHCP or a routing daemon, and every control
plane reboots at some point. A wrong choice is costly, because much depends on it: the kubelet
registers the address, flannel sends its tunnel there, the control plane's certificates name it
and etcd's peers connect to it.

Pod traffic adds a second problem. Pods on different nodes reach each other through a tunnel,
whose packets carry no proof of who sent them. The flavor has to open the tunnel's port in the
node's firewall without letting everyone who reaches the node into the pod network. The node
learns its own address only at boot, after the firewall started.

## The picture

Five ideas carry the chapter. The first starts in `k8s-prepare.service`, the unit of
[chapter 2](from-seven-kinds-to-a-running-kubelet.md) that leads to a running kubelet.

- The node address. `k8s-prepare.service` picks one address for each IP family of the cluster
  before the kubelet starts, and writes them to `/run/k8s/node-ip`. A family's address is fixed,
  by `nodeIP.addresses` of the `Node` document, or picked from the subnets in
  `nodeIP.validSubnets`. The node never picks an address of the pod or service ranges or of an
  interface of the pod network. It waits up to `nodeIP.timeout` for a late address, and a node
  without one starts no kubelet.
- The pin. Once a control plane is an etcd member, by the bootstrap or a join of
  [chapter 3](bringing-up-a-control-plane.md), the agent writes its addresses to
  `/var/lib/k8s/node-ip`. Every later boot waits for exactly those, because etcd's peers know the
  member by its address and its certificates name it.
- The VIP. It is an address of the API server that no machine owns. The control planes hold an
  election in etcd, and the winner adds the address to its own interface.
- The overlay. Every node gets a range of pod addresses. flannel carries packets between the
  ranges in VXLAN, on UDP port 8472, from one node address to another.
- The mark. The firewall accepts some ports only on packets that carry a mark. A small nftables
  table of the flavor sets the mark, and the flavor fills that table once it knows the node's
  addresses or its type.

### A packet from pod to pod

The figure follows one packet from pod a on node1 to pod b on node2. The panel at the top left
shows the packet's addresses and its mark at each step.

<figure class="course-figure" id="fig-packet">
--8<-- "docs/how-it-works/course/figures/net-packet.svg"
<figcaption>Two nodes of one cluster. The packet goes down node1 and up node2.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-packet" markdown>

1. Pod a sends a packet to pod b's address. The packet leaves the pod onto `cni0`, the bridge
   that connects the pods of node1. Nothing wraps it yet.
   { data-lit="packet pod-a f-a1 cni-a" }
2. Pod b's address lies in node2's range, so node1 sends the packet to the device `flannel.1`.
   The device wraps it in a VXLAN packet to UDP port 8472. The outer addresses are the two node
   addresses that `k8s-prepare` picked, because flanneld runs with exactly those.
   { data-lit="f-a2 flannel-a f-a3 eth-a" data-text="pkt-outer='10.0.0.21 to 10.0.0.22, UDP port 8472'" }
3. The packet crosses the network as plain UDP between two nodes. Nothing signs it, so node2
   cannot tell who made it.
   { data-lit="packet eth-a wire eth-b" }
4. On node2 the table `k8s-vxlan` sees the packet before the firewall does. The packet goes to
   UDP port 8472 at node2's own address, and it arrived on the interface that holds this
   address. The table sets the mark bit `0x01000000`.
   { data-lit="f-b1 vxlan" data-text="pkt-mark=0x01000000" }
5. The firewall's input chain accepts UDP port 8472 only with the mark. A second chain of
   `k8s-vxlan` runs after the firewall and removes the mark, so nothing later reads it.
   { data-lit="f-b2 fw" data-set="fw=trusted" data-text="pkt-mark='removed after the firewall'" }
6. `flannel.1` unwraps the packet. The inner packet goes over node2's `cni0` to pod b.
   { data-lit="f-b3 flannel-b f-b4 cni-b f-b5 pod-b" data-text="pkt-outer=none pkt-mark=none" }
7. A forged packet shows what the table is for. It goes to UDP port 8472 too, but at another
   address of node2, or it arrives on another interface. The table sets no mark, and the
   firewall drops the packet.
   { data-lit="vxlan f-b2" data-set="forged=bad f-forged=none fw=refused" data-text="vxlan-note='sets no mark on the forged packet' fw-note='drops UDP 8472 without the mark'" }

</div>

`k8s-prepare` empties the table before it picks and fills it as its last step, so a node counts
as prepared only with its rules in place. `vxlanSourceSubnets` of the `Flannel` document narrows
the mark to packets from the nodes' ranges.

kube-proxy runs on every node in nftables mode and turns the addresses of Services into rules,
with NodePorts only on the node address. CoreDNS answers at the address that `dnsIPs` of the
`Cluster` document gives the primary family, and every kubelet points its pods there.

### What the firewall accepts

The flavor opens four things, two of them through a mark:

| Port | On | Accepted |
| --- | --- | --- |
| TCP 10250 | Every node | Always. The API server calls the kubelet there. |
| TCP 30000 to 32767 | Every node | Always. These are the NodePorts. |
| UDP 8472 | Every node with flannel | With the mark of the table `k8s-vxlan`. |
| TCP 6443, 2379 and 2380 | Control planes | With the mark of the table `k8s-controlplane`. |

A mark carries a fact that the image cannot know. The firewall's rules are part of the image,
and one image runs on workers and control planes. `k8s-prepare` learns the addresses at boot.
`k8s-controlplane.service` reads the node's type from its `Node` document, at boot and whenever
the document changes. Each fills a table of its own, which a reload of the firewall leaves alone.

### The VIP moves

`k8s-vip.service` runs `chalkos-k8s vip` on every control plane of a cluster with a VIP. It
campaigns only while its own API server answers `/readyz`, so the VIP rests on a control plane
that can serve. The figure starts with cp1 as the holder and then takes its API server away.

<figure class="course-figure" id="fig-vip">
--8<-- "docs/how-it-works/course/figures/net-vip.svg"
<figcaption>Three control planes on one network segment, and the election that places the VIP.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-vip" markdown>

1. All three API servers answer `/readyz`, so all three units campaign under `/chalkos/vip`. cp1
   won. It added the VIP to `eth0` as a /32 address and announced it 3 times, 1 second apart,
   with gratuitous ARP. The neighbours send the VIP's traffic to cp1.
   { data-lit="client c-1 vip-1 agent-1 e-1 etcd" }
2. The API server of cp1 stops answering, for example because its own etcd member fails.
   `k8s-vip` asks every 2 seconds.
   { data-lit="agent-1 h-1" data-set="api-1=bad" data-text="ready-1='/readyz: fails' role-1='holder: a check failed'" }
3. After 3 failed checks in a row, cp1 gives the VIP up. It removes the address first and checks
   that it is gone. For a moment no node has the VIP.
   { data-lit="agent-1 client" data-set="vip-1=empty c-1=absent" data-text="role-1='removes the VIP, then resigns'" }
4. Only then cp1 resigns. Until this step its lease kept the standbys from winning, so two nodes
   never answer for the address.
   { data-lit="agent-1 e-1 etcd" data-text="role-1='waits for its API server' etcd-note='election under /chalkos/vip: cp1 resigned, nobody leads'" }
5. One standby wins, here cp2. It adds the VIP to its `eth0` and announces it. The client's next
   connection reaches the API server of cp2.
   { data-lit="etcd e-2 agent-2 client" data-set="vip-2=active c-2=none" data-text="role-2='holder: renews its lease' etcd-note='election under /chalkos/vip: cp2 leads with a lease of 10 seconds'" }
6. The API server of cp1 answers again. cp1 campaigns as a standby, and the VIP stays on cp2.
   { data-lit="h-1 agent-1 e-1" data-set="api-1=none" data-text="ready-1='/readyz: ok' role-1='standby: campaigns'" }

</div>

A holder stops in other ways too. Before a reboot, the hook `vip-release` makes it hand the VIP
off while its API server still answers, and [chapter 6](upgrades-behind-quorum.md) shows where
an upgrade calls it. A holder that leaves etcd, as when it is removed from the cluster, hands
the VIP off first in the same way. A holder that crashes removes nothing, so the VIP has no
holder until etcd lets the lease expire, within 10 seconds. A holder that cannot renew its
lease removes the address 2 seconds before the lease could expire.

This is the `l2` mode, for control planes on one network segment. In the `routed` mode the
holder announces nothing, and a routing daemon announces the VIP instead.
[The BGP extension](the-bgp-extension.md), a deep dive of its own, covers it.

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [The firewall drops what it does not accept](https://chalkos.dev/how-it-works/node/networking/#the-firewall-drops-what-it-does-not-accept)
   on the chalkos site, 2 minutes. Look for what a reload of the firewall replaces.
2. [Each node picks one address per family before the kubelet starts](../networking.md#each-node-picks-one-address-per-family-before-the-kubelet-starts),
   6 minutes. Look for the addresses a node takes only as a last resort, and why.
3. [A control plane's addresses are pinned once it joins etcd](../networking.md#a-control-planes-addresses-are-pinned-once-it-joins-etcd),
   3 minutes. Look for the way out when a pinned address is gone for good.
4. [One healthy control plane holds the VIP](../networking.md#one-healthy-control-plane-holds-the-vip),
   9 minutes. Look for the five ways a holder stops, and for the one that leaves the VIP
   without a holder the longest.
5. [flannel carries pod traffic in VXLAN](../networking.md#flannel-carries-pod-traffic-in-vxlan)
   and
   [The firewall accepts VXLAN only for the node's own addresses](../networking.md#the-firewall-accepts-vxlan-only-for-the-nodes-own-addresses),
   6 minutes. Look for what `vxlanSourceSubnets` adds on the node that forwards a pod's packets.
6. [kube-proxy and CoreDNS give pods services and names](../networking.md#kube-proxy-and-coredns-give-pods-services-and-names)
   and
   [The control-plane ports open only on control planes](../networking.md#the-control-plane-ports-open-only-on-control-planes),
   4 minutes. Look for the four mark bits and the table behind each.

## In the code

| Part | File |
| --- | --- |
| The selector: fixed or picked, and the order of the candidates | `pkg/kubernetes/nodeip/nodeip.go` |
| The cluster's subnets, reserved ranges and last resorts | `pkg/kubernetes/node.go` |
| Waiting for the addresses, the pin and what the VXLAN table gets | `pkg/kubernetes/node/addresses.go` |
| The steps of `k8s-prepare` | `pkg/kubernetes/node/prepare.go` |
| The pin at a bootstrap and at a join | `pkg/agent/bootstrap.go`, `pkg/agent/join.go` |
| The election, the lease and the hand-off | `pkg/kubernetes/vip/election.go` |
| Adding, announcing and removing a VIP | `pkg/kubernetes/vip/vip_linux.go`, `pkg/kubernetes/vip/addresses_linux.go` |
| The election in the agent and its health check | `pkg/agent/vip.go` |
| The unit `k8s-vip.service` | `modules/k8s/agent.nix` |
| The hooks `vip-release` and `vip-resume` around a reboot | `modules/k8s/orchestration.nix` |
| The hand-off before the node leaves etcd | `pkg/agent/etcd.go` |
| flannel, kube-proxy and CoreDNS as add-ons | `pkg/kubernetes/addons/addons.go` |
| The table `k8s-vxlan` | `pkg/kubernetes/vxlan/vxlan.go` |
| The table `k8s-controlplane` | `pkg/kubernetes/units/units.go` |
| The firewall's rules and the units that fill the tables | `modules/k8s/firewall.nix` |

The image opens a port and a port range to everyone, and accepts two marks:

```nix title="modules/k8s/firewall.nix"
--8<-- "modules/k8s/firewall.nix:accept"
```

A mark decides whether a port is open on this node. It does not decide who may connect, and the
comment names that limit.

## Check yourself

Answer each question before you open it.

??? question "A node gets 10.0.2.15 on eth0 and 192.168.100.12 on eth1 from DHCP, and nothing fixes or filters its address. Which one does the kubelet register, and how does the node get the other?"

    `10.0.2.15`. With no subnets, every global unicast address qualifies, and the candidates are
    compared by interface name, so `eth0` comes before `eth1`. The order does not depend on which
    lease arrived first.

    Three settings give the other address: `nodeIP.validSubnets` with `192.168.100.0/24`, the
    same list with `"!10.0.2.0/24"`, or `nodeIP.addresses` in the node's `Node` document.

??? question "An operator changes the `Network` document of a joined control plane, so that it gets a new address inside `nodeIP.validSubnets`. What does the node do at its next boot?"

    It waits for the pinned address, whatever the subnets select. After `nodeIP.timeout` the
    preparation fails with `pinned address ... is not present`, and the node starts neither etcd
    nor the kubelet.

    The pin wins because the other etcd members know this member by the old address, and the
    node's certificates name it. A control plane that came up with the new address could not
    rejoin as the member it was. The operator restores the address, or removes the member and
    reinstalls the node.

??? question "The holder's API server hangs, while the node stays up and reaches etcd. How long does the VIP stay on this node, and what breaks if the holder resigns before it removes the address?"

    Between about 6 and 12 seconds. `k8s-vip` checks every 2 seconds, each check waits at most 2
    seconds for an answer, and the holder gives up after 3 failed checks in a row.

    A holder that resigned first would let a standby win at once. The standby would add and
    announce the address while the old holder still had it. Two nodes would answer for one
    address, and the neighbours would send a connection's packets to either. The lease is what
    prevents this, so the holder keeps it until the address is gone.

??? question "A cluster sets `vxlanSourceSubnets` to the subnet of its nodes. Why does every node then drop VXLAN that its own pods send to that subnet, although the receiving node checks the source?"

    Because the receiving node's check would pass. A node masquerades what its pods send to
    other nodes behind its own address, and that address lies in the ranges. The receiving node
    would take the pod's VXLAN for the node's own and deliver whatever is inside to its pods.
    Only the forwarding node still sees that a pod sent the packet, so the drop belongs there.

??? question "etcd loses its quorum while cp1 holds the VIP. Which node holds the VIP a minute later?"

    None. cp1 cannot renew its lease, so it removes the address 2 seconds before the lease could
    expire. Nobody wins an election without a quorum, so no standby takes over. The loss is
    small, because an API server without etcd cannot answer either.

## Homework

Each exercise stands alone and needs a checkout of chalkos-k8s and Nix. None needs a virtual
machine. Run the commands from the repository's root, inside `nix develop`.

### Observe: a failover and the firewall's rules

About 15 minutes. `TestVIPMovesWhenUnhealthy` runs two elections against one etcd member, with
recorded addresses in place of an interface. It makes the holder's health check fail, and later
succeed again. Write down which log lines you expect, in order. Then run it:

```sh
go test ./pkg/kubernetes/vip -run TestVIPMovesWhenUnhealthy -v -count=1
```

??? success "What the test prints"

    ```text
    === RUN   TestVIPMovesWhenUnhealthy
    === PAUSE TestVIPMovesWhenUnhealthy
    === CONT  TestVIPMovesWhenUnhealthy
    2026/12/23 14:26:06 kubernetes: this node holds the VIPs
    2026/12/23 14:26:06 kubernetes: the API server is not ready; leaving the VIP election
    2026/12/23 14:26:06 kubernetes: this node released the VIPs
    2026/12/23 14:26:06 kubernetes: this node holds the VIPs
    2026/12/23 14:26:10 kubernetes: this node released the VIPs
    2026/12/23 14:26:10 kubernetes: this node holds the VIPs
    2026/12/23 14:26:10 kubernetes: this node released the VIPs
    --- PASS: TestVIPMovesWhenUnhealthy (4.34s)
    PASS
    ```

    The first four lines are steps 1 to 5 of the figure. They share one second, because the test
    checks every 50 milliseconds and the release comes before the resignation, so the standby
    does not wait for a lease. No line marks the first node's return as a standby: a standby
    logs nothing. The last three lines are the end of the test, which stops both elections. The
    holder releases the VIPs, and the other node wins once more before it stops too.

Then evaluate the rules that an image's modules add to the firewall's input chain. Nothing is
built, but the first evaluation takes a few minutes:

```sh
nix eval --raw .#nixosConfigurations.k8s-1-37-kvm.config.networking.firewall.extraInputRules
```

??? success "What the image accepts"

    ```text
    udp dport 3784 meta mark & 0x08000000 == 0x08000000 accept
    meta mark & 0x04000000 == 0x04000000 accept
    tcp dport { 6443, 2379, 2380 } meta mark & 0x02000000 == 0x02000000 accept
    udp dport 8472 meta mark & 0x01000000 == 0x01000000 accept
    ```

    The last two lines are the excerpt above. The first belongs to BFD, which the BGP extension
    uses, and the second to the cluster registry. Every line accepts a mark and no line names an
    address, so the image stays the same for every node.

### Read: the table behind the mark

About 10 minutes. `TestRuleset` in `pkg/kubernetes/vxlan/vxlan_test.go` holds the whole table of
a node with two addresses: an IPv4 address on the interface its packets arrive on, and an IPv6
address that is accepted on any interface, as one on a loopback or dummy interface is. Read the
expected ruleset, and answer before you read the comments in `vxlan.go`:

1. Why does the chain `input` remove the mark before it sets it?
2. What is the chain `clear` for, and why does it run after the firewall?
3. Why does the IPv6 rule test `iifname` where the IPv4 rule tests `fib daddr . iif type local`?

??? success "Answers"

    1. So that only this table's rules set the bit. A packet that arrives with the bit already
       set would otherwise pass the firewall without matching a rule.
    2. It removes the mark once the firewall has decided. The firewall accepts some packets
       before it checks the mark, such as those of established connections, and the mark would
       stay on them. It would also stay on the packet inside VXLAN, where other rules could
       read it.
    3. The IPv4 address is on the interface the packet arrives on, and `fib` checks exactly
       that. A packet for an address on a loopback or dummy interface always arrives on some
       other interface, so that check would refuse every packet. The rule accepts any interface
       but those of the pod network and kube-proxy, where a pod could send VXLAN.

### Change: resign before the address is gone

About 15 minutes. In `pkg/kubernetes/vip/election.go`, the function `handOff` inside `lead`
removes the VIPs with `e.withdraw` and then calls `resign()`. Move the call of `resign()` to the
first line of `handOff`. Write down which promise of this chapter breaks. Then run the package's
tests:

```sh
go test ./pkg/kubernetes/vip -count=1
```

??? success "What the tests say"

    ```text
    --- FAIL: TestVIPHandOffWaitsForTheRemoval (0.95s)
        election_test.go:382: 2 nodes held the VIPs at once
    --- FAIL: TestVIPRemovalKeepsFailing (1.26s)
        election_test.go:404: 1 releases failed before the holder resigned, want it to try again
    --- FAIL: TestVIPReleasedBeforeLeaseExpires (14.56s)
        election_test.go:549: the cut-off holder holds the VIPs
    ```

    The first failure is the promise itself. The test makes the removal fail three times, and
    with the resignation first the standby wins while the address is still on the old holder.
    The third failure shows a second cost. A holder that etcd no longer reaches waits for a
    resignation that cannot succeed, and its address stays past the moment the lease may
    expire. Put the line back, and the tests pass again.

## Next

Chapter 6, [Upgrades behind quorum](upgrades-behind-quorum.md), reboots control planes one at a
time and shows where the hook `vip-release` runs.

To go deeper from here:

- [The BGP extension](the-bgp-extension.md) is the deep dive on the routed VIP and on node
  addresses that a routing daemon provides.
- [Kubernetes networking](../networking.md) has the sections this chapter skipped: the source
  address a node connects from, and why a cluster's address families are fixed.
- [Run a highly available control plane](../../k8s/ha-control-plane.md) sets up three control
  planes behind a VIP and checks that the VIP moves.
