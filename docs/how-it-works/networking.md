---
title: "Kubernetes networking"
description: "How a Kubernetes node picks its addresses and the source it connects from, how dual stack, the VIP, flannel and BGP work, and which ports the control plane opens"
---

# Kubernetes networking

A Kubernetes cluster on chalkos runs on the node's host network, which
[Networking](https://chalkos.dev/how-it-works/node/networking/) describes. On top of it, each node
picks one address per IP family of the cluster, the control planes share a VIP, flannel carries the
pods' traffic between nodes, and kube-proxy and CoreDNS give pods their services and names. The
diagram shows a cluster of three control planes and two workers on one L2 network, with cp1
holding the VIP.
[Addresses, the VIP and pod traffic](course/addresses-the-vip-and-pod-traffic.md), a chapter of
the course, steps through a packet from pod to pod and through a failover of the VIP.

```mermaid
flowchart TD
    client["kubectl, chalkctl"]
    subgraph lan["one L2 network"]
        vip(["VIP 10.0.0.10"])
        cp1["cp1, VIP holder"]
        cp2["cp2"]
        cp3["cp3"]
        w1["w1"]
        w2["w2"]
    end
    client -->|"TCP 6443"| vip
    w1 -->|"API server"| vip
    w2 -->|"API server"| vip
    vip --- cp1
    cp1 <-->|"etcd peers, TCP 2380"| cp2
    cp2 <-->|"etcd peers"| cp3
    cp1 <-->|"etcd peers"| cp3
    w1 <-.->|"VXLAN, UDP 8472, between all nodes"| w2
```

## Each node picks one address per family before the kubelet starts

A node registers one address of each IP family of the cluster. On a control plane, its
certificates name the same addresses, and etcd and the API server advertise the primary family's.
`k8s-prepare.service` picks them before the kubelet starts and writes them to `/run/k8s/node-ip`.

A family's address is fixed or picked:

- Fixed: `nodeIP.addresses` of the node's `Node` document, at most one address per family. By
  default it is the first static address of each family among the `network.address` keys of the
  node's `Network` documents, unless subnets to pick from apply to the node. The node waits until
  an interface holds the address.
- Picked: the node takes the first of its global unicast addresses that `nodeIP.validSubnets` of
  the `Cluster` document selects, or `nodeIP.validSubnets` of the node's own `Node` document, which
  replaces the cluster's list as a whole. A leading `!` excludes a subnet. Addresses are compared
  IPv4 before IPv6, then by interface name and address, so the choice does not depend on the order
  the kernel lists them in. With no subnets, every global unicast address qualifies.

The diagram shows how the node decides for each family.

```mermaid
flowchart TD
    pin{"Control plane pinned in /var/lib/k8s?"} -->|yes| waitpin["Wait for exactly those"]
    pin -->|no| fixed{"nodeIP.addresses set?"}
    fixed -->|yes| waitfixed["Wait until an interface holds it"]
    fixed -->|no| subnets{"validSubnets apply?"}
    subnets -->|yes| match["Pick the first address they select"]
    subnets -->|no| net{"A Network document gives an address?"}
    net -->|yes| waitfixed
    net -->|no| any["Pick the first global unicast address"]
```

The node never picks an address in the pod or service ranges or on an interface of the pod network
or kube-proxy (`flannel*`, `cni*`, `veth*`, `kube-*`). It takes an address of the cluster's
`Endpoint` or a VIP only when nothing else of the family matches, because those move between
control planes. With flannel and two families, the node's IPv4 and IPv6 addresses must be on one
interface.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  nodeIP:
    validSubnets: [10.0.0.0/24, "!10.0.0.200/29"]
  # images: the images of the components, as in examples/control-plane.yaml
```

A subnet that starts with `!` is quoted, because YAML reads an unquoted `!` as a tag.

DHCP leases and addresses that a routing daemon adds can arrive late, so the node looks for its
addresses for up to `nodeIP.timeout` of the `Cluster` document, 300 seconds by default. A node that
finds none runs neither the kubelet nor static pods. Its status stays in the state
`preparation failed: <reason>`, and the reason names the filter and the addresses the node has:

```text
kubernetes: worker, preparation failed: no ipv4 node address matches validSubnets 10.0.0.0/24 (the node has 192.168.1.20 on enp1s0), 5m0s after chalkos-node-addresses.target
```

## A routing daemon can provide the node's addresses

A node's addresses do not have to come from networkd. A routing daemon, such as the FRR of the
flavor's BGP or one an image adds, can announce an address on a loopback or dummy interface. Such
a unit orders itself before `chalkos-node-addresses.target` and is wanted by it. `k8s-prepare`
starts after the target and still waits up to `nodeIP.timeout` for the addresses. chalkos-router's
`frr.service` and the units of FRR's daemons are ordered this way, so FRR runs before the
preparation looks for the node's addresses.

An address on a loopback interface needs the `Flannel` document's `spec.mtu`, because flannel would
take the loopback's MTU. When it is set, a dummy interface holding a node's address needs an MTU of
at least its value, 20 more for an IPv6 address. Otherwise the node refuses to prepare, with a
message such as:

```text
the node's address 10.0.0.11 is on the loopback interface lo, whose MTU flannel would take; set the Flannel document's spec.mtu
```

## A control plane's addresses are pinned once it joins etcd

etcd's peers know a member by the address it joined with, and the control plane's certificates
name that address. When a control plane becomes an etcd member, by bootstrap or by joining, the
agent pins the addresses it picked in `/var/lib/k8s/node-ip`. Every later boot waits for exactly
those, whatever the subnets say. A control plane's addresses can still change in its config, but a
`Network` change that drops a pinned address stops the preparation, so the control plane starts no
etcd:

```text
pinned address 10.0.0.11 is not present, 5m0s after chalkos-node-addresses.target; restore it, or remove the node's etcd member with chalkctl k8s etcd-remove-member --member cp1 and reinstall the node
```

The pin also holds the families the cluster was created with, in their order, so a pinned control
plane refuses a `Cluster` document with other `ipFamilies`. `chalkctl k8s etcd-leave` removes the
pin together with the node's member. A node whose pinned address is gone runs no etcd member that
could answer, so it leaves with `chalkctl k8s etcd-leave --node <node> --through-others`, which
removes its member through the other members.

## Nodes connect from their node address

A control plane must reach the other control planes from an address its etcd certificate names,
because etcd checks a peer's source address against the certificate the peer presents. The
certificate names the node's addresses, its static addresses from the `network.address` and
`address` keys of its `Network` documents, and the loopback addresses. A node address the node
picked from a DHCP lease or by SLAAC is among them, because the preparation issues the certificate
at every boot after it picks the addresses. Other dynamic addresses are not: a lease or SLAAC
address beside a static node address, or an IPv6 temporary address, because the node cannot know
those when the certificate is issued. The kernel picks a connection's source address from the
route it takes, so a route whose source is such an address makes the other members refuse the
node. etcd on the receiving side logs `rejected connection on peer endpoint` with an error such
as `tls: "192.168.1.50" does not match any of DNSNames ["localhost" "cp3"]`.

etcd accepts an address the certificate lacks when DNS ties it to one of the certificate's names,
`localhost` and the node's name: the address's reverse lookup gives such a name, or the name
resolves to the address. A DNS server that registers the host names of DHCP clients, as many home
routers do, can make the node's name resolve to its lease.

etcd is the component that checks. The API server and the kubelet do not look at the source
address, but a wrong one can still break their connections. When the node sends from an address
that the other side answers by another path, as through a router whose stateful firewall sees
only one direction, the node's kubelet times out on its TLS handshakes with the API server at the
VIP, which a bootstrapped control plane serves. A joining control plane runs no API server of its
own until its etcd member is a voter.

With BGP, the node needs nothing more. The routes FRR installs take the `Node`'s address of their
family as their source, as [Announce addresses with BGP](../k8s/bgp.md) describes. On an L2
network without BGP, the kernel picks the source from the connected route, and three setups make
it pick an address outside the certificate:

- An IPv6 interface holds the node's static address and a SLAAC or temporary address in the same
  prefix, and the kernel prefers the dynamic one.
- The node's IPv4 address is a secondary address on an interface whose primary address is a DHCP
  lease.
- The node's address sits on a dummy or loopback interface, and the routes to the other nodes go
  out of a port that holds a dynamic address.

### Check which source a control plane picks

At every status, each control plane looks up the route to every other etcd member's peer
address, one lookup per address, and compares its source with the addresses of its certificate.
A source the certificate lacks is a problem in the node's section of `chalkctl status`:

```text
source address: reaches etcd peers from an address its certificates lack, which etcd refuses; see https://k8s.chalkos.dev/how-it-works/networking/#nodes-connect-from-their-node-address
  PEER  ADDRESS       SOURCE        NODE ADDRESS
  cp2   192.168.1.12  192.168.1.50  192.168.1.11
```

A joining control plane whose etcd member does not start checks the members of the cluster it
joins instead. The `route-get` diagnostic shows the route to any address, with its source as
`prefsrc`:

```sh
chalkctl node diag cp1 route-get address=192.168.1.12
```

```text
[{"dst":"192.168.1.12","dev":"enp1s0","prefsrc":"192.168.1.50","flags":[],"uid":0,"cache":[]}]
```

### Keep SLAAC and temporary addresses out of the source

An IPv6 interface with a static node address and router advertisements for the same prefix gets
a SLAAC address beside it. Both match a peer in the prefix equally, so the kernel may take the
SLAAC address. `useAutonomousPrefix: false` keeps the advertisements' routes and gateway but forms
no address from their prefixes:

```yaml
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-lan}
spec:
  match: {name: enp1s0}
  network: {address: ["fd00::11/64"], ipv6AcceptRA: true}
  ipv6AcceptRA: {useAutonomousPrefix: false}
```

Temporary addresses, the privacy addresses of RFC 4941, are the kernel's preferred source while
they exist. chalkos images keep NixOS's `networking.tempAddresses = "default"`, which sets the
kernel's `use_tempaddr` to 2: form temporary addresses and prefer them. networkd sets it to 0 on
every interface a `Network` document configures, unless the document sets
`ipv6PrivacyExtensions`. An Ethernet port without a `Network` document falls back to the image's
DHCP unit, which leaves the kernel's setting in place, so such a port forms temporary addresses
and sends from them. Give every port that reaches the other control planes a `Network` document,
and leave `ipv6PrivacyExtensions` out of it.

A static address that the node receives on but should never send from, such as a service address
in the node's prefix, takes a preferred lifetime of 0. The kernel then deprecates it: it accepts
traffic to the address and never picks it as a source.

```yaml
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-lan}
spec:
  match: {name: enp1s0}
  network: {address: ["fd00::11/64"]}
  address:
    - {address: "fd00::53/64", preferredLifetime: 0}
```

### Make a secondary IPv4 address the source

The kernel sends to an IPv4 subnet from the interface's primary address in it, the first address
in the subnet the interface got. When the DHCP lease came first, it is the primary address.
Replace the static address's subnet route with one whose preferred source is the node's address;
`addPrefixRoute: false` keeps networkd from adding its own route for the address:

```yaml
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-lan}
spec:
  match: {name: enp1s0}
  network: {dhcp: ipv4}
  address:
    - {address: 192.168.1.11/24, addPrefixRoute: false}
  route:
    - {destination: 192.168.1.0/24, preferredSource: 192.168.1.11}
```

networkd installs the lease's subnet route with the DHCP route metric of 1024, so the route above,
of metric 0, wins.

### Send from an address on a dummy interface

A node whose address sits on a dummy or loopback interface reaches the other nodes' addresses
through routes over a port. Without BGP those are static routes, and each one names the node's
address as its preferred source:

```yaml
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-lan}
spec:
  match: {name: enp1s0}
  network: {dhcp: ipv4}
  route:
    - {destination: 10.0.9.12/32, gateway: 192.168.1.12, preferredSource: 10.0.9.11}
    - {destination: 10.0.9.13/32, gateway: 192.168.1.13, preferredSource: 10.0.9.11}
```

`10.0.9.11` is the node's address on its dummy interface, and the other control planes hold
`10.0.9.12` and `10.0.9.13` the same way, each with routes to the others.

## The address families of a cluster are fixed once it exists

`ipFamilies` of the `Cluster` document lists the families of the cluster, the primary one first:
`[ipv4]` by default, or both in either order. Every node has one address of each family, pods get
one of each, and services get one of each family they ask for.

Each family has its own ranges, fields of the `Cluster` document keyed by `ipv4` and `ipv6`:

| Field | IPv4 default | IPv6 default |
| --- | --- | --- |
| `podCIDRs` | `10.244.0.0/16` | `fd00:10:244::/56` |
| `serviceCIDRs` | `10.96.0.0/12` | `fd00:10:96::/112` |
| `dnsIPs` | the service range's 10th address, `10.96.0.10` | the service range's 10th address, `fd00:10:96::a` |
| `nodeCIDRMaskSizes` | `24` | `64` |

A cluster with IPv6 as its primary family and IPv4 beside it, on the default ranges:

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  ipFamilies: [ipv6, ipv4]
  # images: the images of the components, as in examples/control-plane.yaml
```

The cluster DNS service has an address of the primary family alone, as kubeadm's does, because the
kubelet gives pods one name server. It still answers A and AAAA queries.

The families, the pod ranges, the service ranges and the DNS addresses are fixed once a node holds
Kubernetes materials, as
[How Kubernetes runs on a node](overview.md#some-settings-are-fixed-once-a-node-holds-materials)
explains. A worker whose Node lacks a pod range of one of the cluster's families reports the
problem in its state, such as `joined: the Node has no ipv6 pod range`.

## One healthy control plane holds the VIP

A VIP is an address of the API server that no single machine owns. One healthy control plane holds
it at a time, so the cluster endpoint stays reachable while a control plane reboots or fails.
`vip.endpointRef` of the `Cluster` document names the `Endpoint` whose addresses are the VIPs, at
most one per family. The documents go into the files every node gets:

```yaml
apiVersion: chalkos.dev/v1alpha1
kind: Endpoint
metadata: {name: api}
spec:
  addresses: [10.0.0.10]
  ports:
    - {name: apiserver, port: 6443}
    - {name: chalkd, port: 50000}
---
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  vip: {endpointRef: {name: api}}
  # images: the images of the components, as in examples/control-plane.yaml
```

The `chalkd` port of the API's `Endpoint` matters to workers: they renew their node certificates
at the chalkd of a control plane at that endpoint, as
[Kubernetes certificates](certificates.md#node-certificates-renew-within-the-cluster) describes.

`k8s-vip.service` runs `chalkos-k8s vip` on every control plane of a cluster with VIPs. It takes
part in an election held in etcd under `/chalkos/vip`. When it starts, it removes any VIP a run
before it left behind. It campaigns only while its local API server answers `/readyz`. The winner
adds every VIP to an interface as a /32 or /128 host address. In the `l2` mode, the default, it
announces each address it adds 3 times, 1 second apart, with gratuitous ARP and unsolicited
neighbour advertisements, so switches and neighbours send its traffic to the new holder at once.
While it holds the VIPs, it checks every 2 seconds and adds back an address that has gone missing,
which it then announces again. An IPv6 VIP is added without duplicate address detection and with a
preferred lifetime of 0, so it answers, but the holder's own connections never pick it as their
source.

The interface is the one `vip.interface` of the node's `Node` document names, or else the one
holding the node's address of that family. The interface is the node's own, so it goes into the
node's `Node` document, and only on a control plane: the render refuses `vip.interface` on a
worker, which never holds the VIP.

In the `routed` mode, set with `vip: {endpointRef: {name: api}, mode: routed}`, the holder adds the
VIPs the same way but sends no gratuitous ARP and no neighbour advertisements. A routing daemon on
the node, such as the flavor's BGP, announces the addresses of the interface instead, and withdraws
them when the holder removes them. Every control plane names that interface in `vip.interface`,
usually a dummy interface the routing daemon announces, and the image refuses a routed VIP on a
control plane without one:

```text
the Cluster's VIP is routed, so a control plane needs vip.interface: the interface it adds the VIP to, such as a dummy interface its routing daemon announces
```

The `Network` document of that interface sets `keepConfiguration: "yes"`, networkd's
`KeepConfiguration=yes`, so that networkd keeps addresses it did not configure itself, the VIP
among them. The control planes then need no shared L2 network, and clients reach the VIP through
the routers that learn the route. A failover takes the election's time plus the time the routing
daemons need to withdraw the route on the old holder, announce it from the new one and pass the
change through their peers. [Announce addresses with BGP](../k8s/bgp.md) sets it up.

The election runs on an etcd lease of 10 seconds, and every control plane checks its API server
every 2 seconds. The diagram shows the states of one control plane's `k8s-vip`.

```mermaid
stateDiagram-v2
    state "Waiting for its API server" as Waiting
    state "Standby, campaigning" as Standby
    state "Holder" as Holder
    [*] --> Waiting: k8s-vip starts
    Waiting --> Standby: API server answers /readyz
    Standby --> Holder: wins the election
    Standby --> Waiting: 3 failed checks in a row
    Holder --> Waiting: 3 failed checks, or the lease lost
    Holder --> [*]: k8s-vip stops and resigns
```

What happens to the VIP depends on how its holder stops:

- When the holder's API server fails three checks in a row, the holder removes the addresses and
  resigns, and another control plane takes over.
- When `k8s-vip` stops, it removes the addresses, resigns and revokes its lease, so the next
  holder takes over without waiting.
- When the holder crashes or loses its network, the VIP is unheld until the lease expires, within
  10 seconds. A holder that cannot renew the lease removes the addresses 2 seconds before etcd
  could let it expire, so two nodes never hold the same address.
- Without an etcd quorum nobody can win the election, and nobody holds the VIP.
- A holder checks that the addresses are gone before it resigns. While their removal fails, it
  tries again until etcd could let its lease expire, at most for the lease's 10 seconds, and then
  resigns. It keeps trying to remove them after that. Until it succeeds, it does not campaign,
  and `vip-release` fails with the reason within 45 seconds. The same holds for addresses an
  earlier `k8s-vip` left behind when it starts.

Two events make a holder hand the VIP off while its API server still answers. Before a reboot, the
hook `vip-release` asks `k8s-vip` for it. When a control plane leaves etcd, as in
`chalkctl node remove`, the agent asks first. The node then stands down from the election for 10
minutes, so that it does not win the VIP back meanwhile. If the reboot is called off or the leave
fails, the node takes part again at once: a run calls the hook `vip-resume`, and the agent asks
`k8s-vip` itself. Without that request, the node takes part again once the 10 minutes have passed.
This happens if the run was killed, if the node cannot be reached, or if its image lacks
`vip-resume`, as in the first upgrade to a release that has it.

A control plane's API server also fails its readiness when its own etcd member is unhealthy, so the
VIP moves away from a control plane whose etcd member fails. `chalkctl status` shows each control
plane's part as `vip: holder` or `vip: standby`, and the descriptor reads it as the role
`vipHolder`. A node that cannot read its interfaces' addresses shows `vip: unknown` with the reason
and takes the role, so `vip-release` still runs before its reboot. When the materials change the
etcd CAs, as in a rotation, `k8s-vip` releases the VIPs and starts the election again with the new
materials.

## flannel carries pod traffic in VXLAN

The agent applies the pod network as an add-on: flannel, unless the image's
`chalkos.k8s.cni.provider` is `none`. flannel carries pod traffic between nodes in VXLAN on UDP
port 8472, one device per family (`flannel.1` and `flannel-v6.1`). flanneld uses the node's
addresses as the kubelet registered them, and masquerades what pods send to other nodes behind
them.

flannel's devices get the MTU of the interface holding the node's address, minus 50. `spec.mtu` of
the `Flannel` document sets the network's MTU instead, and is required when the node's address is
on a loopback interface. IPv6 VXLAN needs 70 bytes rather than 50, so with IPv6 in use, set it to
the network's MTU minus 20:

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Flannel
metadata: {name: default}
spec:
  mtu: 1480
```

A cluster has at most one `Flannel` document, and every node holds the same one. Only images whose
pod network is flannel accept the document; for another image it is an unknown kind. An image
built with `chalkos.k8s.cni.provider = "none"` installs no pod network and ships every CNI
reference plugin, for clusters whose `Addon` documents bring their own. Opening that network's
ports is then up to the image's NixOS modules.

## A CNI DaemonSet installs its plugins on the node

Network plugins such as Cilium, Calico or flannel's own chart run a DaemonSet that copies its CNI
plugins and writes its CNI configuration onto each node through `hostPath` volumes. Their default
paths work on chalkos nodes without changes to the chart:

| Path | What it holds |
| --- | --- |
| `/opt/cni/bin` | The plugins a DaemonSet copies. A tmpfs of its own, mounted `nosuid,nodev` with execution allowed. It is empty at each boot until the DaemonSet copies its plugins again. |
| `/etc/cni/net.d` | A link to `/var/lib/cni/net.d` on VAR, containerd's CNI configuration directory, which keeps its files across reboots. |

containerd searches `/opt/cni/bin` first and then the plugins the image ships from
`chalkos.k8s.cni.plugins`, so a DaemonSet's plugin wins over the image's plugin of the same name.
The rest of `/etc` stays read-only.

Because the CNI configuration survives a reboot, the kubelet can report the Node as Ready before the
DaemonSet's pod runs again. An image that names the DaemonSets in `chalkos.k8s.cni.daemonSets`, such
as `[ "kube-system/cilium" ]`, makes an upgrade or a reboot wait until their pods on the node have
started since the boot and are Ready before it goes on to the next node. Each of them must run a pod
on every node with this image. Otherwise the run stops at a node without one and leaves it cordoned.

## The firewall accepts VXLAN only for the node's own addresses

VXLAN carries pod packets unauthenticated, so the firewall accepts it only when it is sent to one of
the node's own addresses. It accepts it on the interface that holds the address. When the address
is on a loopback or dummy interface, it accepts it on any interface but those of the pod network
and kube-proxy, where pods could send it. The node picks its addresses after the firewall started,
so `k8s-prepare` fills a table of its own, `k8s-vxlan`, with the addresses it picked. The table
marks such packets with the bit `0x01000000`, and the firewall accepts what carries the mark. The
preparation empties the table before it picks, so no VXLAN is accepted while the addresses are
being picked or when none are found.

`vxlanSourceSubnets` of the `Flannel` document narrows this to sources in the given ranges, one or
more per family. They must hold every node's addresses and may not overlap the pod or service
ranges. With them, the node also drops VXLAN that pods send through it to those ranges: the node
masquerades pod traffic behind its own address, which lies in the ranges, so the other nodes would
take such VXLAN for this node's own. Without them, VXLAN is accepted from any source, so pods can
reach the other nodes' VXLAN port too.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Flannel
metadata: {name: default}
spec:
  vxlanSourceSubnets: [192.168.1.0/24]
```

The render of the output `k8s-cluster` refuses a node whose fixed addresses lie outside the
ranges. A node that picks its addresses at boot checks the picked ones against the ranges again,
and refuses to prepare when one lies outside.

A node in no cluster accepts no VXLAN and drops all VXLAN that it forwards, whoever sent it. The
log of `k8s-prepare` then says `the cluster's ranges are unknown`, which is no fault on such a
node.

## kube-proxy and CoreDNS give pods services and names

The agent applies kube-proxy as a DaemonSet in nftables mode, the mode the node's firewall and
flannel use too. kube-proxy serves NodePorts only on the node's own addresses, one per family, as
the kubelet registered them. The agent applies CoreDNS at the primary family's address of the
`Cluster` document's `dnsIPs`. The kubelet configuration of every node names the cluster's DNS
address and domain, so pods resolve through CoreDNS.

## A cluster can run without kube-proxy

A cluster whose CNI routes Services itself, such as Cilium with its kube-proxy replacement, uses
images built with `chalkos.k8s.kubeProxy.enable = false`. flannel routes no Services, and it reaches
the API server through one, so these images also set `chalkos.k8s.cni.provider = "none"`. The pods
of the cluster's own CNI must reach the API server at the cluster's endpoint, because no Service
works before the CNI runs.

Every image of the cluster needs the same setting, the workers' images too, because all nodes hold
the same `Cluster` document. An image with kube-proxy requires `images.proxy` in it, and an image
without kube-proxy refuses the field. chalkctl does not send a node a config that its image refuses,
and names the field:

```text
chalkctl: the config of cp1: Cluster "default": - at '/spec/images': missing property 'proxy'
chalkctl: the config of cp1: Cluster "default": - at '/spec/images': additional properties 'proxy' not allowed
```

### Switch a running cluster

These steps are for a cluster whose images already set `chalkos.k8s.cni.provider = "none"` and whose
own CNI is running. A cluster with flannel must change its CNI first, which this page does not
describe: without kube-proxy's rules, flannel no longer reaches the API server.

Switch in a run of its own, not together with an upgrade to a new Kubernetes minor. When the new
image's kubelet is newer than the running API server, `chalkctl upgrade` first gives the control
planes the new config on the image they run, as
[The plan hook holds the API server to the skew policy](upgrades.md#the-plan-hook-holds-the-api-server-to-the-skew-policy)
describes. That image still requires `images.proxy`, so the run stops at the first control plane,
before any node changes. Finish the Kubernetes upgrade with `images.proxy` in place, then switch.
`chalkctl config apply` cannot switch a cluster either: it leaves the nodes on their images, which
still require the field.

The control planes do not delete a kube-proxy that already runs. The CNI's documentation says when
to turn on its own routing of Services. The `kubectl` commands below use a
[kubeconfig of this cluster](../k8s/kubeconfig.md#write-an-admin-kubeconfig), so that they cannot
delete the kube-proxy of another one. To take kube-proxy out:

1. Build the images with the option off, name them in `chalkos.yaml`, and remove `images.proxy` from
   the `Cluster` document. Note its value first, because step 4 can need that image.
2. Upgrade every node. The run gives each node the image and the config together, and kube-proxy
   keeps running on all of them:

    ```sh
    chalkctl upgrade --cluster lab --secrets=lab.json
    ```

3. Once every control plane runs the new image, delete kube-proxy's objects:

    ```sh
    kubectl --kubeconfig kubeconfig delete -n kube-system daemonset,configmap,serviceaccount kube-proxy
    kubectl --kubeconfig kubeconfig delete clusterrolebinding chalkos:node-proxier
    ```

    A control plane on the old image applies them again whenever
    [its agent applies the add-ons](control-plane.md#the-agent-applies-the-add-ons-and-the-addon-documents),
    at boot among others. One that rolls back to the old image does so too.

4. Wait until this command finds no pod:

    ```sh
    kubectl --kubeconfig kubeconfig get pods -n kube-system -l k8s-app=kube-proxy
    ```

    Then clear kube-proxy's rules from every node. Its nftables tables `ip kube-proxy` and
    `ip6 kube-proxy` outlive its pods and go on sending the traffic of Services to the pods they
    last knew. A reboot clears them: reboot the nodes one at a time with
    [`chalkctl node reboot`](https://chalkos.dev/reference/cli/chalkctl_node_reboot/). kube-proxy's
    own cleanup clears them without a reboot. Run it on each node, with the image from step 1:

    ```sh
    kubectl --kubeconfig kubeconfig debug node/w1 -n kube-system --profile=sysadmin \
      --image=registry.k8s.io/kube-proxy:v1.37.3@sha256:<digest> \
      -- /usr/local/bin/kube-proxy --cleanup
    ```

    The command prints the name of the pod it creates and does not wait for the cleanup. Once
    `chalkctl node diag w1 nft-ruleset` shows neither table, delete that pod:

    ```sh
    kubectl --kubeconfig kubeconfig delete pod -n kube-system node-debugger-w1-krjz6
    ```

## The control-plane ports open only on control planes

Every node with Kubernetes accepts the kubelet's port 10250, the NodePort range 30000 to 32767, and
marked VXLAN. `k8s-controlplane.service` opens the API server's port 6443 and etcd's ports 2379 and
2380 on a node whose `Node` document has the type `controlplane`, and closes them on a worker. It
does so at boot and whenever the `Node` document changes, through a table of its own,
`k8s-controlplane`, which marks the ports with the bit `0x02000000` for the firewall to accept. The
firewall's reloads leave both tables alone.

Two features open ports the same way, on the nodes that need them: the cluster registry's port,
5000 by default, through the table `k8s-registry` and the bit `0x04000000`, and BFD's UDP port 3784
from the BGP peers with BFD, through the table `k8s-bfd` and the bit `0x08000000`.

## BGP runs on chalkos-router's FRR

On an image with `chalkos.k8s.bgp.enable`, the default, a node whose config holds a `BGPSpeaker`
runs FRR as chalkos-router's `nixosModules.frr` runs it. The output `k8s-frr` renders FRR's config
from the node's `BGPSpeaker`, its `BGPPeer` documents and its `Node`, with
`chalkos-k8s render frr`:

- FRR redistributes the connected routes of the speaker's export interfaces through a route-map
  that matches those interfaces, so an address added to one of them, the VIP among them, is
  announced at once and withdrawn when it goes. zebra announces an IPv6 VIP, deprecated with a
  preferred lifetime of 0, like any other address.
- Each `BGPPeer` becomes a peer group. Its outbound route-map passes only the routes with an empty
  AS path, those the node originates, and its inbound route-map passes the default routes or
  nothing.
- A password reaches FRR as a credential of `frr.service`, which fills in the placeholder of the
  rendered config.

A change of the documents reloads FRR, which applies the difference and keeps the sessions it
leaves alone, as [BGP on a router](https://router.chalkos.dev/how-it-works/bgp/#a-delivery-reloads-frr)
describes. A delivery that adds the first `BGPSpeaker` starts FRR, and one that removes the last
stops it. The node's section of `chalkctl status` lists the sessions:

```text
bgp:
  PEER  NEIGHBOR  STATE  UP  RECEIVED  SENT  BFD
  r1    enp0s3    Idle   -   0         0     unknown
```

[Announce addresses with BGP](../k8s/bgp.md) sets BGP up.

## Limits

- An `l2` VIP needs the control planes on one L2 network, through which clients reach the VIP,
  because its holder announces it with ARP and neighbour advertisements. A `routed` VIP needs no
  shared network, but `k8s-vip` does not announce it itself: it needs BGP, or another routing
  daemon, on every control plane, and its failover takes as long as that daemon and its peers need
  to move the route. A load balancer or a DNS name in front of the control planes works instead of
  either.
- On control planes, etcd's ports 2379 and 2380 are open to every source, not only to the
  cluster's nodes. etcd accepts only clients and peers with a certificate of its CA there.
- Every packet the node receives has the mark bits `0x02000000` and `0x04000000` cleared, which the
  firewall's rules for the control plane's and the cluster registry's ports use, so a pod network
  of the cluster's own (`chalkos.k8s.cni.provider = "none"`) must not use them.
- The address families and their order, the pod ranges, the service ranges and the DNS addresses
  of a cluster are fixed once it exists. A change needs a new cluster.
- Within `vxlanSourceSubnets` a source address can be forged. The kernel drops an IPv4 packet that
  claims the node's own address as its source, but has no such check for IPv6.
- A control plane whose pinned address is gone does not start etcd or the control plane until the
  address returns, or until the node leaves etcd with `chalkctl k8s etcd-leave --through-others`
  and is reinstalled.

## Related pages

- [Networking](https://chalkos.dev/how-it-works/node/networking/): the host network a Kubernetes
  node runs on.
- [How Kubernetes runs on a node](overview.md) and [The control plane](control-plane.md).
- [Run a highly available control plane](../k8s/ha-control-plane.md),
  [Plan a cluster](../k8s/plan.md) and [Announce addresses with BGP](../k8s/bgp.md).
- [Configure Kubernetes](../k8s/configure.md) for the `Flannel` document.
- [Troubleshoot Kubernetes](../k8s/troubleshooting.md) for VXLAN and MTU problems.
- [Kinds](../reference/kinds.md) for every field of `Cluster`, `Node`, `Flannel`, `BGPSpeaker` and
  `BGPPeer`.
