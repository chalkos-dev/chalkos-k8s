---
title: "k8s kinds"
description: "Every kind of k8s.chalkos.dev/v1alpha1 with its fields, types and defaults, the flags chalkos-k8s refuses in extraArgs, and the objects the control planes apply"
---

# k8s kinds

The k8s flavor adds seven kinds to the images that import `chalkos-k8s.nixosModules.k8s`, all in
the API group and version `k8s.chalkos.dev/v1alpha1`. A node's config holds them beside chalkos's
own kinds, such as `Endpoint`, `Network` and `Secret`, which
[chalkos's kinds reference](https://chalkos.dev/reference/kinds/) lists.

| Kind | Per node | In the image when | What it configures |
| --- | --- | --- | --- |
| [`Cluster`](#cluster) | one | always | The cluster: API endpoint, families, ranges, VIP, component images and flags |
| [`Node`](#node) | one | always | The node's type, registration, address, VIP interface and kubelet flags |
| [`Flannel`](#flannel) | one | `chalkos.k8s.cni.provider` is `flannel`, the default | flannel's VXLAN |
| [`Addon`](#addon) | several | always | Kubernetes objects the control planes apply |
| [`ClusterRegistry`](#clusterregistry) | one | `chalkos.k8s.registry.enable`, on by default | The cluster registry |
| [`BGPSpeaker`](#bgpspeaker) | one | `chalkos.k8s.bgp.enable`, on by default | The node's side of its BGP sessions |
| [`BGPPeer`](#bgppeer) | several | `chalkos.k8s.bgp.enable`, on by default | A BGP neighbour of the node |

Every document has `apiVersion`, `kind`, `metadata.name` and `spec`. A name is lower-case letters,
digits, `-` and `.`, starting and ending with a letter or digit. The tables below give each field
of `spec` by its path, its type, and its default, or `required` for a field without one. A field
whose type includes `null` may be left out or set to `null`.

The descriptor of the flavor refuses a cluster whose nodes hold different `Cluster` specs, or
different `Flannel` specs, so every node of a cluster gets the same `Cluster` and `Flannel`
documents. Fields that a node keeps once it holds Kubernetes materials, its certificates and keys
of the cluster, are marked as fixed in their description: the node refuses a config that changes
them, and the change takes a reinstall.

The source of these tables is the JSON Schema each image's build writes for each kind, which the
repository keeps under `test/fixtures/schemas/`.

## Cluster

The Kubernetes cluster the node belongs to: its API server's endpoint, its address families and
ranges, its VIP, the lifetime of its service-account tokens, the images of its components and the
flags of its control-plane components.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  ipFamilies: [ipv4, ipv6]
  images:
    apiServer: registry.k8s.io/kube-apiserver:v1.37.3@sha256:05b7c09a7dc5d38e11545a2ec250ceb20818e1f829b41f8049c9661ad527043d
    controllerManager: registry.k8s.io/kube-controller-manager:v1.37.3@sha256:ed1be36e74994185f6101bc9cdb3cc25d656d2468482a968702cc53bf1535678
    scheduler: registry.k8s.io/kube-scheduler:v1.37.3@sha256:ebc35049e21a5c3df28340b1006d4d13ed5b46f7f5fcfffee28fe4a6823be189
    proxy: registry.k8s.io/kube-proxy:v1.37.3@sha256:23bd6f84bdabd332579825cb9d370588b66d8c0072bc98b9f7eff6019be1ce78
    etcd: registry.k8s.io/etcd:3.7.0-0@sha256:1f445fa5dd06b08f3c0cf9f46e2891e9bc66cbf7e0b9c66627c40658edf4bc98
    coredns: registry.k8s.io/coredns/coredns:v1.14.6@sha256:1ba6f47265602e2e50a9c4669e3a955e4298a0d30dc82f39293d4bf1a851e0ff
    pause: registry.k8s.io/pause:3.10.2@sha256:412c4a7219cb8a299a37337f3d87810c5340095322e15594a1637785adad0f17
    flannel: ghcr.io/flannel-io/flannel:v0.28.9@sha256:d666a036197fe6c8928f82b670d89f38f5830d25e70bfcc35641da06f03cfcad
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `endpoint.endpointRef.name` | string | required | The `Endpoint` document of the cluster's Kubernetes API server. Every node of the cluster names it alike. |
| `endpoint.endpointRef.port` | string or null | — | The name of the Endpoint's port the API server serves at. |
| `allowSchedulingOnControlPlanes` | boolean | `false` | Whether workloads run on control-plane nodes, which otherwise register with the taint `node-role.kubernetes.io/control-plane:NoSchedule`. Fixed once the node holds Kubernetes materials. |
| `ipFamilies` | list of `ipv4`, `ipv6` | `[ipv4]` | Address families of the cluster, the primary one first, each once. Fixed once the node holds Kubernetes materials. |
| `podCIDRs.ipv4` | CIDR | `10.244.0.0/16` | Address range of the family's pods; each node gets a part of it. |
| `podCIDRs.ipv6` | CIDR | `fd00:10:244::/56` | As `podCIDRs.ipv4`, for IPv6. |
| `serviceCIDRs.ipv4` | CIDR | `10.96.0.0/12` | Address range of the family's services, at most 2^20 addresses. |
| `serviceCIDRs.ipv6` | CIDR | `fd00:10:96::/112` | As `serviceCIDRs.ipv4`, for IPv6. |
| `dnsIPs.ipv4` | IP or null | `null` | Service address of the cluster DNS in the family's service range; null is its 10th address. Pods use the primary family's. |
| `dnsIPs.ipv6` | IP or null | `null` | As `dnsIPs.ipv4`, for IPv6. |
| `nodeCIDRMaskSizes.ipv4` | integer, 1 to 128 | `24` | Prefix length of each node's part of the family's pod range. |
| `nodeCIDRMaskSizes.ipv6` | integer, 1 to 128 | `64` | As `nodeCIDRMaskSizes.ipv4`, for IPv6. |
| `domain` | DNS name | `cluster.local` | DNS domain of the cluster, a lower-case DNS name without a trailing dot. Fixed once the node holds Kubernetes materials. |
| `nodeIP.timeout` | integer, at least 1 | `300` | Seconds a node waits at boot for its address. |
| `nodeIP.validSubnets` | list of string | `[]` | Subnets in CIDR notation that nodes without a fixed address pick theirs from at boot, unless a `Node` gives its own; a leading `!` excludes one. Empty takes any global unicast address. |
| `serviceAccount.maxTokenExpirationSeconds` | integer, 3600 to 2^32 | `3600` | Longest lifetime in seconds of a service-account token the API server issues. A pod or client that asks for a longer token gets one of this lifetime, and no token is extended past it. The finish of a rotation of the service-account key waits this long after the switch. |
| `vip.endpointRef` | object or null | `null` | The `Endpoint` whose addresses are the API server's virtual addresses, at most one per family; null means no VIP. |
| `vip.endpointRef.name` | string | required in `endpointRef` | The Endpoint's name. |
| `vip.endpointRef.port` | string or null | — | Not read: the VIP takes the Endpoint's addresses alone. |
| `vip.mode` | `l2` or `routed` | `l2` | How the node holding the VIP makes its addresses reachable: `l2` adds them to an interface and announces them with gratuitous ARP and unsolicited neighbour advertisements; `routed` adds them as host addresses, /32 or /128, and announces nothing, so a routing daemon on the node announces them. In `routed`, every control plane names its `vip.interface`. |
| `images.apiServer` | versioned image reference | required | Image of the API server. |
| `images.controllerManager` | versioned image reference | required | Image of the controller-manager. |
| `images.scheduler` | versioned image reference | required | Image of the scheduler. |
| `images.proxy` | versioned image reference | required | Image of kube-proxy. An image without kube-proxy refuses it. |
| `images.etcd` | image reference | required | Image of etcd, which control planes run. |
| `images.coredns` | image reference | required | Image of CoreDNS, the cluster DNS. |
| `images.pause` | image reference | required | Image of the pod sandbox, which containerd runs for every pod. |
| `images.flannel` | image reference | required | Image of flannel. An image whose CNI is flannel requires it, and an image with another CNI refuses it. |
| `extraArgs.kube-apiserver` | map of string | `{}` | Extra flags of the API server; see [Protected flags](#protected-flags). |
| `extraArgs.kube-controller-manager` | map of string | `{}` | Extra flags of the controller-manager; see [Protected flags](#protected-flags). |
| `extraArgs.kube-scheduler` | map of string | `{}` | Extra flags of the scheduler; see [Protected flags](#protected-flags). |
| `extraArgs.etcd` | map of string | `{}` | Extra flags of etcd; see [Protected flags](#protected-flags). |

containerd pulls each image as written: a registry, a repository and a tag, a digest or both.
Written as `repository:tag@sha256:<digest>`, it is pulled by its digest. The tag of a versioned
image reference is its Kubernetes version, `v<major>.<minor>.<patch>` with an optional suffix such
as `-rc.1`. The image's checker compares it with the kubelet's and the other components' by
Kubernetes's version skew policy, as [Upgrade Kubernetes](../k8s/upgrade-kubernetes.md) describes.

An extra flag is named without its leading dashes, with letters, digits, `_`, `.` and `-`,
starting with a letter or digit. It overrides chalkos-k8s's own flag of that name, except the
protected flags, which are refused.

Besides the fields fixed by their description, a node that holds Kubernetes materials refuses a
config that changes the pod range, the service range or the cluster DNS address of a family both
configs have. chalkctl compares `endpoint`, `ipFamilies`, `domain`, `podCIDRs`, `serviceCIDRs`,
`dnsIPs` and `serviceAccount.maxTokenExpirationSeconds` across the nodes of a cluster in the cluster
files, and refuses a config that differs from another node's.

## Node

The node's part in the Kubernetes cluster: its type, the provider ID, labels and taints it
registers with, its address, the interface of the VIP and its kubelet's flags.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec:
  type: worker
  labels: {topology.kubernetes.io/zone: rack-1}
  taints:
    - {key: dedicated, value: storage, effect: NoSchedule}
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `type` | `controlplane` or `worker` | required | Type of the node in the cluster. Fixed once the node holds Kubernetes materials. |
| `labels` | map of string | `{}` | Kubernetes labels the node registers with. Fixed once the node holds Kubernetes materials. |
| `taints` | list of object | `[]` | Kubernetes taints the node registers with. Fixed once the node holds Kubernetes materials. |
| `taints[].key` | string | required | Taint key. |
| `taints[].value` | string or null | `null` | Taint value; null for a taint without a value. |
| `taints[].effect` | `NoSchedule`, `PreferNoSchedule` or `NoExecute` | required | Effect of the taint on pods that do not tolerate it. |
| `providerID` | string or null | `null` | Provider ID the node registers with, such as `kubevirt://w1`, which the kubelet sets as the Node object's `spec.providerID`; null registers the node without one. It holds no whitespace, quotes, control characters or backslashes, as it is one of the kubelet's arguments. Fixed once the node holds Kubernetes materials. |
| `nodeIP.addresses` | list of IP or null | `null` | Fixed addresses of the node, at most one per family; null takes the first static address of each family unless `validSubnets` apply. |
| `nodeIP.validSubnets` | list of string or null | `null` | Subnets the node picks its address from, which replace the Cluster's `nodeIP.validSubnets` as a whole; null takes the Cluster's. |
| `vip.interface` | string or null | `null` | Interface the node adds the Cluster's VIP addresses to while it holds them; null means the one holding the node's address of their family, which a routed VIP does not allow. Only control planes hold the VIP, so a worker that names one is refused. |
| `kubeletExtraArgs` | map of string | `{}` | Extra flags of the kubelet, named as `extraArgs` of the Cluster names them; see [Protected flags](#protected-flags). |

A control plane of a cluster whose VIP is `routed` must name `vip.interface`.

## Flannel

The settings of flannel, the cluster's CNI, for the VXLAN between the nodes.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Flannel
metadata: {name: default}
spec:
  vxlanSourceSubnets: [192.168.100.0/24, "fd00:100::/64"]
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `mtu` | integer, at least 1, or null | `null` | MTU flannel's VXLAN assumes for the network between the nodes; its VXLAN devices and the pods get 50 less. Null takes the MTU of the interface holding the node's address. |
| `vxlanSourceSubnets` | list of CIDR | `[]` | Ranges flannel's VXLAN must come from, one of each family at least; empty takes VXLAN from any source. |

## Addon

Kubernetes objects that the control planes apply to the cluster. `Addon` is a withheld kind: its
documents reach only `k8s-agent.service`, never `/run/chalkos/config`, because the objects may be
Secrets.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Addon
metadata: {name: 10-team}
spec:
  objects:
    - apiVersion: v1
      kind: Namespace
      metadata: {name: team}
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `objects` | list of object | `[]` | Kubernetes objects the control planes apply as they are with server-side apply after chalkos-k8s's own, in this order; the objects of several Addon documents in the order of their names. A worker applies none. |
| `objects[].apiVersion` | string | required | The object's API version. |
| `objects[].kind` | string | required | The object's kind. |
| `objects[].metadata` | object | required | The object's metadata; the object's other fields pass as written. |

[Objects the control planes apply](#objects-the-control-planes-apply) lists what comes before
them.

## ClusterRegistry

The cluster registry: `chalkos-k8s-registry` on the nodes whose static addresses its endpoints name,
every control plane among them. containerd on every node pulls the images of the mirrored hosts
from it first, before their `Mirror` endpoints and the hosts themselves.
[The cluster registry](../k8s/cluster-registry.md) sets it up.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: ClusterRegistry
metadata: {name: default}
spec:
  mirrors: [docker.io, ghcr.io, registry.k8s.io]
  endpoints: ["fdc8:a1b2:c3d4:ff::11", "fdc8:a1b2:c3d4:ff::12"]
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `mirrors` | list of string | required | Registry hosts whose images containerd pulls from the cluster registry first, as image references name them, without a port; `docker.io` is Docker Hub. The cluster registry holds an image below its host's name, in lower case: docker.io/library/nginx is `<endpoint>/docker.io/library/nginx`. Each host once. |
| `endpoints` | list of IP | required | IP addresses of the nodes that serve the cluster registry, in the order nodes pull from them; a node that serves it pulls from itself first. A node serves it when one of these is one of its static addresses, the `Address=` values of its `Network` documents, and every control plane serves it. An image pushed to the cluster registry goes to each, and nothing copies images between them. Each address once. |
| `port` | integer, 1024 to 65535 | `5000` | TCP port the cluster registry serves on, over HTTPS with the node certificate; 1024 or above, as chalkos-k8s-registry runs without privileges. |
| `readerCAs` | list of string | `[]` | PEM certificates of other clusters' CAs whose node and client certificates may read from the cluster registry, but never write, delete or collect garbage. The cluster's revocation lists and retired names do not apply to them. A node of another cluster pulls with a `Registry` document for each endpoint that sets `ca` to this cluster's CA and `clientCertificate` to `cluster`. While the other cluster's CA rotates, list both of its CAs. |

## BGPSpeaker

The node's side of its BGP sessions: its AS number, its router ID and the interfaces whose addresses
FRR announces to every `BGPPeer`. [Announce addresses with BGP](../k8s/bgp.md) sets it up.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: BGPSpeaker
metadata: {name: default}
spec:
  asn: 65000
  routerID: 0.0.0.11
  export: {interfaces: [node0]}
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `asn` | integer, 1 to 4294967295 | required | AS number of the node. It stays while the node holds a BGPSpeaker; a new one takes a delivery without the BGPSpeaker first. |
| `routerID` | IPv4 address or null | `null` | Router ID in the form of an IPv4 address other than 0.0.0.0, unique within the node's AS; null takes the first IPv4 address of the Node's `nodeIP.addresses`, which a node without one cannot. |
| `export.interfaces` | list of interface names | required | Interfaces whose addresses FRR announces, each named by a `Network` document's `[Match] Name=`: an address of /32 or /128 as itself, another as its subnet. The VIP is announced while the node holds it on one of them, its Node's `vip.interface`. Each interface once. |

FRR passes on no route it learns from a peer, so the node is no transit.

## BGPPeer

A BGP neighbour of the node: its AS number, the address or interfaces of its sessions, their password
and BFD, and the routes the node takes from it. A node with `BGPPeer` documents needs a
`BGPSpeaker`.

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: BGPPeer
metadata: {name: fabric}
spec:
  asn: 65001
  interfaces: [fabric0, fabric1]
  password: {secretRef: {name: bgp, key: password}}
```

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `asn` | integer, 1 to 4294967295 | required | AS number of the neighbour. It stays; a new one takes a BGPPeer of another name. |
| `address` | IP or null | `null` | Unicast address of the neighbour, neither loopback nor link-local, on a subnet of an interface of the node, as eBGP runs with a TTL of 1. One session to it, or bound to the one interface of `interfaces`. Null for unnumbered sessions on `interfaces`. A session to an IPv4 address carries IPv4 routes alone, and one to an IPv6 address without an interface IPv6 routes alone; bound to an interface, a session to an IPv6 address carries both. One BGPPeer per address across the node's BGPPeers. |
| `interfaces` | list of interface names or null | `null` | Interfaces of the sessions, each named by a `Network` document's `[Match] Name=`. Without `address`, an unnumbered session on each, to the neighbour's IPv6 link-local address, which carries IPv4 and IPv6 routes; with `address`, the one interface its session is bound to. While the node has an unnumbered session, FRR sends router advertisements on these interfaces with a router lifetime of 0; without one, it sends none. No interface carries the unnumbered sessions of two BGPPeers. |
| `password` | object or null | `null` | Key of a `Secret` that holds the sessions' TCP MD5 password, of 1 to 80 printable characters without white space; null for none. |
| `password.secretRef.name` | string | required in `password` | The Secret's name: letters, digits, `.`, `_` and `-` alone. |
| `password.secretRef.key` | string | required in `password` | The key in the Secret: letters, digits, `.`, `_` and `-` alone. |
| `bfd` | boolean | `true` | Whether BFD watches each session, so that FRR ends it within about a second of its link failing. |
| `import` | `default` or `none` | `default` | Routes the node takes from the neighbour: `default` its default routes, 0.0.0.0/0 and ::/0, alone; `none` nothing. zebra installs a default route from BGP only while the node has no other. |

A BGPPeer names `address`, `interfaces` or both, and with `address` at most one interface.

## Protected flags

`extraArgs` of the `Cluster` and `kubeletExtraArgs` of the `Node` refuse the flags below, in any
spelling: the Kubernetes components take `_` for `-`, so `anonymous_auth` names `anonymous-auth`
too. Every other flag takes the document's value, also one chalkos-k8s sets.
[Add flags to the control plane's components](../k8s/configure.md#add-flags-to-the-control-planes-components)
names the open flags to set with care.

### API server

`extraArgs.kube-apiserver` refuses `anonymous-auth`, which chalkos-k8s leaves out on purpose, and
every flag chalkos-k8s sets on the API server:

- `advertise-address`, `allow-privileged`, `secure-port`, `service-cluster-ip-range`
- `authentication-config`, `authorization-mode`, `enable-bootstrap-token-auth`
- `client-ca-file`, `kubelet-certificate-authority`, `kubelet-client-certificate`,
  `kubelet-client-key`
- `etcd-cafile`, `etcd-certfile`, `etcd-keyfile`, `etcd-servers`
- `encryption-provider-config`
- `proxy-client-cert-file`, `proxy-client-key-file`, `requestheader-allowed-names`,
  `requestheader-client-ca-file`, `requestheader-extra-headers-prefix`,
  `requestheader-group-headers`, `requestheader-username-headers`
- `service-account-issuer`, `service-account-key-file`, `service-account-signing-key-file`,
  `service-account-max-token-expiration`, `service-account-extend-token-expiration`
- `tls-cert-file`, `tls-private-key-file`

Three flags chalkos-k8s sets take the document's value: `kubelet-preferred-address-types`,
`profiling` and `tls-min-version`. Every flag chalkos-k8s does not set, such as `v`,
`audit-log-path` or `feature-gates`, passes.

`enable-admission-plugins` adds its plugins to chalkos-k8s's `NodeRestriction`.
`disable-admission-plugins` must not name `NodeRestriction`, which keeps each kubelet to its own
Node and pods, or `ValidatingAdmissionPolicy`, which runs the admission policy of retired node
names.

The API server refuses to start with some flags next to those chalkos-k8s sets, so
`extraArgs.kube-apiserver` refuses them too:

| Flags | Conflict with |
| --- | --- |
| `oidc-issuer-url`, `oidc-client-id`, `oidc-ca-file`, `oidc-username-claim`, `oidc-username-prefix`, `oidc-groups-claim`, `oidc-groups-prefix`, `oidc-signing-algs`, `oidc-required-claim` | `authentication-config` |
| `authorization-config`, `authorization-policy-file`, `authorization-webhook-config-file` | `authorization-mode=Node,RBAC` |
| `admission-control` | `enable-admission-plugins` |
| `service-account-signing-endpoint` | `service-account-signing-key-file` and `service-account-key-file` |

### Controller-manager

`extraArgs.kube-controller-manager` refuses the flags for its credentials, the CAs it trusts and
gives to pods, and the keys it signs with:

- `kubeconfig`, `authentication-kubeconfig`, `authorization-kubeconfig`,
  `use-service-account-credentials`
- `client-ca-file`, `requestheader-client-ca-file`, `root-ca-file`
- `service-account-private-key-file`
- every `cluster-signing-*` flag except `cluster-signing-duration`: chalkos-k8s names the signers,
  and the lifetime of the certificates they issue stays tunable

It also refuses `master`, which chalkos-k8s does not set and which would replace the API server's
address in `kubeconfig`.

### Scheduler

`extraArgs.kube-scheduler` refuses `kubeconfig`, `authentication-kubeconfig` and
`authorization-kubeconfig`, and `master` for the same reason as the controller-manager's.

### etcd

`extraArgs.etcd` refuses every flag chalkos-k8s sets on etcd except `listen-metrics-urls` and
`snapshot-count`:

- `name`, `data-dir`, `initial-cluster`, `initial-cluster-state`
- `advertise-client-urls`, `initial-advertise-peer-urls`, `listen-client-urls`, `listen-peer-urls`
- `cert-file`, `key-file`, `client-cert-auth`, `trusted-ca-file`
- `peer-cert-file`, `peer-key-file`, `peer-client-cert-auth`, `peer-trusted-ca-file`

It also refuses three flags chalkos-k8s does not set, because they undo those above:

| Flag | Conflicts with | Effect |
| --- | --- | --- |
| `config-file` | `client-cert-auth` and every other flag | etcd ignores all its flags next to a configuration file |
| `listen-client-http-urls` | `listen-client-urls` | etcd asks for no client certificate at an `http` URL |
| `wal-dir` | `data-dir` | etcd's log is lost with its container |

It takes `force-new-cluster`, but leave that unset, because it removes every other member from etcd
at each start. [`chalkctl k8s etcd-recover`](operations.md#etcd-recover) starts etcd with it once,
after all other control planes were lost, and refuses while `extraArgs.etcd` sets it.

### Kubelet

`kubeletExtraArgs` refuses these flags. A refused `node-labels` or `register-with-taints` names the
`Node` document's `labels` and `taints` instead, and a refused `provider-id` names its
`providerID`.

- `anonymous-auth`, `authentication-token-webhook`, `authorization-mode`, `client-ca-file`,
  `read-only-port`
- `bootstrap-kubeconfig`, `kubeconfig`, `cert-dir`, `rotate-certificates`, `tls-cert-file`,
  `tls-private-key-file`
- `config`, `config-dir`, `pod-manifest-path`
- `image-credential-provider-bin-dir`, `image-credential-provider-config`
- `hostname-override`, `node-ip`, `node-labels`, `provider-id`, `register-with-taints`

A kubelet flag's name and value hold no whitespace, quotes, control characters or backslashes,
because the flags reach the kubelet through an environment file that systemd splits at whitespace
and strips quotes from.

## Objects the control planes apply

A bootstrapped control plane's `k8s-agent.service` applies these objects in this order, with
server-side apply as field manager `chalkd`:

| Order | Objects |
| --- | --- |
| 1 | RBAC: `chalkos:cluster-admins` binds the group `chalkos:cluster-admins` of admin kubeconfigs to `cluster-admin`; `chalkos:selfnodeclient` lets kubelets renew their own client certificates; `chalkos:apiserver-kubelet` gives the API server access to the kubelets |
| 2 | kube-proxy, as a DaemonSet in nftables mode, in images whose `chalkos.k8s.kubeProxy.enable` is on |
| 3 | flannel, in images whose `chalkos.k8s.cni.provider` is `flannel` |
| 4 | CoreDNS |
| 5 | The objects of the `Addon` documents |

The admission policy `chalkos-revoked-nodes`, which refuses the writes of retired node names, is
not among them: a control plane applies it whenever the list of retired names changes.

## What runs on each type of node

Every node of the cluster runs `k8s-prepare.service`, which prepares its addresses, certificates
and kubelet flags, `containerd.service`, `kubelet.service`, `k8s-agent.service` and
`k8s-vip.service`. The type of the `Node` decides what else runs:

| `Node` type | Runs besides |
| --- | --- |
| `controlplane` | etcd, the API server, the controller-manager and the scheduler as static pods; the agent's control-plane loop, which applies the objects above and approves kubelet serving certificates; the VIP election |
| `worker` | Nothing else; its agent and VIP units have no control plane to run |

Sources:
`modules/k8s/kinds.nix`, `modules/k8s/bgp-kinds.nix`, `modules/k8s/registry.nix`,
`pkg/kubernetes/flags.go` and `pkg/kubernetes/addons/addons.go`.
