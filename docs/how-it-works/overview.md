---
title: "How Kubernetes runs on a node"
description: "What the k8s flavor adds to a chalkos node: its units, the agent and its hooks, the materials, the documents that describe the cluster, and the node's registries"
---

# How Kubernetes runs on a node

chalkos-k8s runs upstream Kubernetes in the layout kubeadm uses, without kubeadm. It is an
out-of-tree flavor of chalkos: a set of NixOS modules, `chalkos-k8s.nixosModules.k8s`, which an
image lists beside chalkos's own modules. The image then carries the flavor `k8s` and accepts the
kinds of the API group `k8s.chalkos.dev/v1alpha1`. chalkd, the node's API, stays chalkos's own: it
delivers the config and the materials and runs the flavor's hooks, and it knows nothing of
Kubernetes.

The `Node` document of a node gives its type, and the type decides what runs. The diagram shows
the parts of each type of node.
[A flavor's anatomy](course/a-flavors-anatomy.md), the first chapter of the course, places each
part on an extension point of chalkos, and
[From seven kinds to a running kubelet](course/from-seven-kinds-to-a-running-kubelet.md) steps
through a worker's way to a registered Node.

```mermaid
flowchart TB
    subgraph cp["Control plane"]
        cpagent["k8s-agent"]
        cpprep["k8s-prepare"]
        cpkubelet["containerd and the kubelet"]
        pods["Static pods: etcd, API server, controller-manager, scheduler"]
        cpprep -->|renders at boot| pods
        cpagent -->|renders at bootstrap or join| pods
        cpkubelet -->|runs| pods
    end
    subgraph worker["Worker"]
        wprep["k8s-prepare"]
        wkubelet["containerd and the kubelet"]
        wprep -->|kubeconfig and flags| wkubelet
    end
    subgraph plain["Node whose config holds no cluster"]
        pchalkd["chalkd, no kubelet"]
    end
    wkubelet -->|registers at the cluster endpoint| pods
    addons["Cluster objects: RBAC, kube-proxy, flannel, CoreDNS, Addon objects"]
    cpagent -->|applies through the API server| addons
```

containerd and the kubelet are systemd units of the image. etcd, the API server, the
controller-manager and the scheduler run as static pods from the images the config names.
Certificates come from the cluster's secrets file instead of `kubeadm init`. The first control
plane initialises etcd once, when `chalkctl config apply` brings the cluster up, and the other
control planes join etcd on their own. [The control plane](control-plane.md) describes the static
pods, the bring-up, the joins and the add-ons.

## The flavor runs as units, an agent and hooks

The flavor's work on a node is split between systemd units, one long-running agent, and hooks
that chalkd runs on behalf of chalkctl:

| Unit | What it does |
| --- | --- |
| `k8s-prepare.service` | Picks the node's addresses and writes the kubelet's files and, on a control plane, the control plane's certificates and static pods, below `/run/k8s`, before the kubelet starts. |
| `kubelet.service`, `containerd.service` | Run the node's containers. The kubelet starts only once the node is in a cluster and holds a kubeconfig. |
| `k8s-agent.service` | The agent, `chalkos-k8s agent`. On a control plane it applies the add-ons, approves the kubelets' serving certificates, renews the control plane's certificates, and joins the node to etcd until it is a member. |
| `k8s-vip.service` | `chalkos-k8s vip`, the VIP election of a control plane, with the capability to add the VIPs to an interface. |
| `k8s-controlplane.service` | Makes etcd's directory and opens the control plane's ports on a control plane, and closes them on a worker. |
| `k8s-containerd-config.service`, `k8s-registry-mirrors.service`, `k8s-registry-credentials.service` | Write containerd's pod sandbox image, its registry hosts, and the kubelet's registry credentials from the config. |
| `k8s-registry.service` | The cluster registry, on the nodes that serve it. |
| `frr.service` | BGP, on a node whose config holds a `BGPSpeaker`. |

`k8s-prepare`, `k8s-controlplane`, `k8s-agent` and `k8s-vip` run as root in chalkos's sandbox
[`chalkosLib.sandbox.hardened`](https://chalkos.dev/reference/extension-api/#chalkoslibsandboxhardened),
and `/run` is read-only for them too. Each adds only what it needs:

| Unit | Capabilities | Writes to |
| --- | --- | --- |
| `k8s-prepare.service` | `CAP_NET_ADMIN`, only on an image with flannel and the firewall, to load the table for VXLAN | `/run/k8s`, `/var/lib/k8s`, `/var/lib/kubelet` |
| `k8s-controlplane.service` | `CAP_NET_ADMIN`, only on an image with the firewall, to load the table for the control plane's ports | `/var/lib` |
| `k8s-agent.service` | none | `/run/k8s`, `/var/lib/k8s`, `/var/lib/etcd`, `/var/lib/kubelet` |
| `k8s-vip.service` | `CAP_NET_ADMIN` to add the VIPs, `CAP_NET_RAW` to announce them | `/run/k8s` |

The sandbox limits what each process can do itself. The units still run as root, so each can ask
systemd over its socket to start any unit, and all but `k8s-controlplane` can write the static pods
below `/run/k8s`, which the kubelet runs. The agent also connects to containerd's socket, to stop
the control plane's pods while it [recovers
etcd](control-plane.md#etcd-starts-alone-once-to-recover-from-the-last-member).

containerd and the kubelet are not limited this way, because they run the containers and mount their
volumes. `k8s-nvidia-cdi.service`, on an image with NVIDIA's driver, is not either: which
capabilities it needs is not yet tested on a node with a GPU.

The agent holds the node's state and the materials, from which it issues its own clients of etcd and
the API server. It answers on the Unix socket `/run/k8s/agent.sock`, which only root may open, with
JSON over HTTP, such as `GET /status`, `GET /facts`, `POST /bootstrap` or `POST /drain`.

The hooks are thin clients of that socket. One program, `chalkos-k8s-hooks`, serves every hook of
the flavor, such as `status`, `bootstrap`, `drain` or `etcd-members`. chalkd runs a hook in a
transient, sandboxed unit, after it checked that the caller holds the role the hook's declaration
names, and the hook asks the agent and answers chalkd. Most hooks that cannot reach the agent
answer `RETRY`, so chalkctl asks again rather than failing a run on an agent that is still
starting. `status`, `etcd-health` and `api-servers` answer `OK` and report the node's part as
unknown or down, and `check-delivery` lets the delivery pass.
[The agent, the hooks and operations](course/the-agent-the-hooks-and-operations.md), a chapter of
the course, follows one operation from chalkctl to etcd, call by call.

The image also carries an orchestration descriptor: which hooks chalkctl calls, on which nodes,
and when. It names the phases of a reboot (`beforeReboot`, `ready`, `afterReboot`), of a delivery
(`beforeDelivery`, `delivered`), of a removal (`remove`, `revoke`), of the cluster's bring-up
(`bootstrap`, `join`) and of its rotations, and the operations of `chalkctl k8s`. chalkctl reads
the descriptor from the images of the cluster files, so the flavor needs no code in chalkctl.
[Orchestrate a flavor](https://chalkos.dev/build/orchestrate-a-flavor/) describes the descriptor
in general, and [Write a flavor out of tree](https://chalkos.dev/build/write-a-flavor/) the
pattern of agent, hooks and grants.

## The image fixes the kubelet, the config names the other images

Each image fixes the parts of Kubernetes that run on the host: containerd, the CNI plugins and the
kubelet of the release `chalkos.k8s.version` selects, by default the newest in
`modules/k8s/releases.nix`. chalkos-k8s builds the kubelet from Kubernetes's source and publishes
one image per minor release and platform, such as `k8s-1-37-kvm` and `k8s-1-37-metal`. The image
records the kubelet's release and its pod network as its flavor facts, in
`/etc/chalkos/flavor-facts.json`, which the descriptor reads as `node.image`:

```json
{"cni": "flannel", "kubernetes": "1.37.3"}
```

The `images` block of the [`Cluster`](../reference/kinds.md) document names every other image: the
API server, the controller-manager, the scheduler, kube-proxy, etcd, CoreDNS, the pod sandbox and,
on an image with flannel, flannel. containerd pulls them through the node's `Registry` and
`Mirror` documents, as [Registries and mirrors](https://chalkos.dev/operate/registries/) describes.

The tags of the API server, the controller-manager, the scheduler and kube-proxy name their
Kubernetes version. The image holds these versions to Kubernetes's version skew policy against its
kubelet, so a config whose API server is older than the kubelet is refused with a message that
ends:

```text
images.apiServer: v1.36.7 is older than the image's kubelet 1.37; a kubelet must not be newer than the API server, so upgrade the control plane first
```

An upgrade of the kubelet is an image upgrade, as [Kubernetes upgrades](upgrades.md) describes.

## The type of a node decides what runs

`spec.type` of the node's `Node` document decides what the node is in Kubernetes, so control planes
and workers boot the same image:

- A `controlplane` runs containerd, the kubelet, and etcd and the control plane as static pods. It
  receives every Kubernetes CA with its key, and the agent runs the control plane's loop on it.
- A `worker` runs containerd and the kubelet. It receives the certificates of two CAs and a
  kubelet client certificate issued for its name.

A node whose config holds neither a `Node` nor a `Cluster` document is in no cluster.
`k8s-prepare` has nothing to prepare there, and the kubelet does not start. The node's boot is
healthy all the same, and its status says
`kubernetes: no cluster: the node's config gives none for this image`. A config that holds one of
the two documents without the other is refused:

```text
no Cluster: the config of a node whose image runs Kubernetes holds one Cluster document
no Node: the config of a node whose image runs Kubernetes holds one Node document
```

A node keeps its type once it holds Kubernetes materials, because the materials of a control plane
and of a worker differ. The image's change rules read the core fact `materials` and refuse
another type:

```text
the config changes the node's type from "worker" to "controlplane"; a node keeps its type once it holds Kubernetes materials, so keep it, or reinstall the node as a controlplane
```

## The materials and their grants decide what each unit reads

The Kubernetes materials are the CAs and keys of the cluster's secrets file that a node receives
when chalkctl delivers its materials. The image declares them in `chalkos.secrets`, with one share
for the control planes and one for every other node. chalkd keeps them on STATE and hands each
unit the ones its grant names as systemd credentials, such as `material_ca.cert.pem`.
`k8s-prepare`, `k8s-agent` and `k8s-vip` are granted the Kubernetes materials the node holds, and
`k8s-registry-mirrors` and `k8s-registry` the node's own certificate. chalkd restarts a granted
unit when a delivery changes its materials, because a unit reads its credentials when it starts.
[Kubernetes certificates](certificates.md#each-node-holds-the-materials-of-its-type) lists the
materials of each type.

A node without materials runs no kubelet. chalkctl delivers a node its first materials with its
first `chalkctl config apply` of the cluster, which is how a new node joins.
`chalkctl config apply <node> --materials` delivers them again, as [Deliver a node's
materials](https://chalkos.dev/operate/change-config/#deliver-a-nodes-materials) describes.

Before a delivery, chalkd runs the flavor's delivery check, `check-delivery`. It refuses materials
of another type than the `Node` document gives the node, and a worker's kubelet certificate for
another node. While the agent adds the node's etcd member or recovers etcd, it answers `RETRY`, so
the delivery waits rather than restarting the agent in the middle.

## Seven kinds of document describe the cluster

Everything but what the image fixes is config, in documents of the group `k8s.chalkos.dev`:

- One `Cluster` document: the cluster's API endpoint, its address families and ranges, the DNS
  domain, how nodes pick their addresses, the VIP, scheduling on control planes, the lifetime of
  service-account tokens, the images of the components and extra flags of the control plane.
- One `Node` document: the node's type, provider ID, labels, taints, addresses, extra flags of its
  kubelet, and the interface it holds the VIP on.
- At most one `Flannel` document, on images with flannel: the MTU flannel assumes and the ranges
  its VXLAN must come from.
- Any number of `Addon` documents: Kubernetes objects the control planes apply.
- At most one `ClusterRegistry` document, on images with `chalkos.k8s.registry.enable`: the
  cluster registry's hosts and endpoints.
- One `BGPSpeaker` and any number of `BGPPeer` documents, on images with `chalkos.k8s.bgp.enable`:
  the node's BGP sessions.

[Kinds](../reference/kinds.md) lists every field. The cluster's documents go into the files the
`Cluster` of the cluster files gives every node, and a node's `Node` into its own file, as
[Cluster files give each node a set of files](https://chalkos.dev/how-it-works/node/config/#cluster-files-give-each-node-a-set-of-files)
describes. The `Cluster` document references the `Endpoint` of the API server, which every node
holds alike. Every field but the endpoint and the images has a default, so a control plane of a
one-family cluster needs no more than these documents, from the repository's
`examples/control-plane.yaml`:

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec: {type: controlplane}
---
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  images:
    apiServer: registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773
    controllerManager: registry.k8s.io/kube-controller-manager:v1.37.3@sha256:93a91189c9d78dff3143362a1e475a3edd04e8f01b91e621f23fdac3dea7cf8d
    scheduler: registry.k8s.io/kube-scheduler:v1.37.3@sha256:baff652412202ea98dddc5caa2070800afb267374b3527b344105ae16689f933
    proxy: registry.k8s.io/kube-proxy:v1.37.3@sha256:bc290f252d4d1dbfd92dbfc66acf2d1f5a83855a0f3e2656e2acb0128dcfcea2
    etcd: registry.k8s.io/etcd:3.7.0-0@sha256:6ecefbe2510c4a30573a62a4d6dd175acf881ca67003fcd91849a16df7a724d5
    coredns: registry.k8s.io/coredns/coredns:v1.14.6@sha256:900f9c109f7a33545d3c811516e8376df9019147b750f5ce3e254468769176ea
    pause: registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4
    flannel: ghcr.io/flannel-io/flannel:v0.28.9@sha256:708a2c9c1cfbfe529d1dbb249cb7113af117f3ed26b5e3e4c8ee015e10555204
---
apiVersion: chalkos.dev/v1alpha1
kind: Endpoint
metadata: {name: api}
spec:
  addresses: [10.0.0.11]
  ports:
    - {name: apiserver, port: 6443}
```

## The output k8s-cluster renders the node's cluster

The units do not read the documents themselves. The output `k8s-cluster` renders them with
`chalkos-k8s render cluster`, from the node's `Node`, `Cluster`, `Flannel`, `Endpoint`, `Host`,
`Network` and `Volume` documents and the image's flavor facts. It writes two files below
`/run/chalkos/outputs/k8s-cluster`:

- `cluster.json`, the cluster as this node sees it: its type, the endpoint, the families and
  ranges, the VIP, the images and flags, the image's kubelet release as `version`, and the
  Kubernetes version of `images.apiServer`'s tag as `apiServerVersion`;
- `node.json`, the node's own settings: its name, host name, addresses, provider ID, labels and
  taints.

chalkd renders the output at every boot and on every delivery that changes its inputs. A render
that fails, such as one for a label the kubelet would not start with, makes the node refuse the
delivery. A changed output restarts `k8s-prepare` and the kubelet, then the agent and `k8s-vip`,
which read the cluster when they start.

## Every node holds the same Cluster and Flannel specs

Each node builds the cluster from its own documents, so the nodes' documents must agree. Two
checks hold them to it:

- The fields of the `Cluster` kind marked fixed per cluster, among them `endpoint`, `domain`,
  `ipFamilies`, the ranges and `serviceAccount.maxTokenExpirationSeconds`, are compared across the
  nodes of the cluster files. `chalkctl validate` names the nodes that disagree, and
  `chalkctl config apply` refuses to deliver to them, as
  [Guard changes](https://chalkos.dev/build/guard-changes/) describes for any kind.
- The descriptor's consistency rules refuse a run whose nodes hold different `Cluster` or
  `Flannel` specs, or more than one document of either kind:

```text
the nodes' Cluster documents differ; every node of a cluster holds the same Cluster spec
```

What differs from node to node goes into each node's `Node` document: `type`, `providerID`,
`labels`, `taints`, `kubeletExtraArgs`, `nodeIP` and `vip.interface`.

## Some settings are fixed once a node holds materials

The cluster's certificates, etcd and the ranges the control plane allocated were made for some
settings, so the image's change rules refuse a change of `ipFamilies`, `podCIDRs`, `serviceCIDRs`,
`dnsIPs` or `domain` on a node that holds Kubernetes materials:

```text
the config changes the cluster's podCIDRs from ipv4 10.244.0.0/16 to ipv4 10.245.0.0/16; they are fixed once the node holds Kubernetes materials, so keep them, or reinstall the node into a new cluster
```

The kubelet applies a node's labels and taints, and the control-plane taint that
`allowSchedulingOnControlPlanes` decides, only when it registers the node. `providerID`, `labels`,
`taints` and `allowSchedulingOnControlPlanes` are therefore fixed too, and kubectl changes the
Node object instead:

```text
the config changes the node's labels; the value applies when the node registers with the cluster, so changing it on a running node changes nothing; change the Node object with kubectl label instead, or reinstall the node
```

## k8s-prepare readies the node before its kubelet starts

`k8s-prepare.service` runs at boot, after the node's addresses settled, and again whenever the
output or the materials change. It:

1. picks the node's addresses, as [Kubernetes networking](networking.md) describes;
2. on a control plane, issues the control plane's certificates into `/run/k8s/pki`, unless
   [the ones there still fit](certificates.md#a-control-plane-issues-its-certificates-at-every-boot);
3. writes the kubelet's configuration, flags, CA bundle and kubeconfig to `/run/k8s/kubelet`, the
   kubeconfig last of them, because the kubelet starts once it exists;
4. on a control plane that is an etcd member, renders the static pods into `/run/k8s/manifests`;
5. fills the firewall's VXLAN table with the picked addresses, on an image with flannel.

A step that fails removes what the attempt wrote, so the kubelet never starts on half a
preparation, and writes the reason to `/run/k8s/prepare.error`. The status then shows
`preparation failed: <reason>`.

The kubelet's configuration, `/run/k8s/kubelet/config.json`, is the same on every node of the
cluster:

- webhook authentication and authorisation, no anonymous access and no read-only port;
- the systemd cgroup driver and `protectKernelDefaults`;
- the cluster's DNS address and domain;
- `rotateCertificates` and `serverTLSBootstrap`;
- the static pods in `/run/k8s/manifests`.

What differs per node goes into `$KUBELET_ARGS`: the node's name in the cluster files, its
addresses, its provider ID, labels and taints, and the extra flags of its `Node` document. A
control plane registers with the taint `node-role.kubernetes.io/control-plane:NoSchedule` unless
the `Cluster` document sets `allowSchedulingOnControlPlanes: true`. The kubelet may not set
`node-role.kubernetes.io/` labels on its own Node, so the agent on each control plane labels its
Node `node-role.kubernetes.io/control-plane` through the API server once the kubelet registered
it, and sets the label again when it is gone. This worker carries fast storage and keeps other
workloads off:

```yaml
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec:
  type: worker
  labels: {node.kubernetes.io/storage: ssd}
  taints: [{key: dedicated, value: storage, effect: NoSchedule}]
```

## containerd pulls through the mirrors of the node

containerd's own config is built with the image and is read-only. Besides `runc`, it holds the
runtime handlers of `chalkos.k8s.containerd.runtimes`, which a `RuntimeClass` names in its
`handler`. containerd reads CDI specifications from the image's `/etc/cdi` and from
`/var/run/cdi`, where units write them at boot. Three units write the parts that come from
config:

- `k8s-containerd-config.service` writes the pod sandbox's image of the `Cluster` document to
  `/run/containerd/conf.d/k8s.toml`, which containerd imports.
- `k8s-registry-mirrors.service` writes a `hosts.toml` per registry below
  `/run/containerd/certs.d` from the `Mirror`, `Registry` and `ClusterRegistry` documents. It
  writes them to a new directory and swaps it in with one rename, so containerd never finds the
  directory half written. containerd reads the files on every pull. A pull that runs during the
  swap can combine a `hosts.toml` of the old config with the certificates of the new one. If it
  fails, the next attempt reads the new files only.
- `k8s-registry-credentials.service` writes the kubelet's registry credentials, as
  [Pods pull private images with node credentials](#pods-pull-private-images-with-node-credentials)
  describes.

Each `hosts.toml` lists the endpoints of the registry's `Mirror` in order, then the registry
itself. A registry whose `Registry` sets `insecure` is reached over plain HTTP and gets a file even
without a `Mirror`. For HTTPS, `Registry.spec.ca` adds trust for that server even when it
has no mirrors. A PEM bundle is stored alongside its `hosts.toml`, while `cluster` refers
to the node's current cluster CA bundle. A `Mirror` endpoint is verified with the `ca` of the
`Registry` for the endpoint's own host, not with that of the registry it mirrors.

A `Registry` with `clientCertificate: cluster` makes containerd present the node's certificate to
that host, both as the registry itself and as the endpoint of a `Mirror`. `k8s-registry-mirrors`
writes the certificate and its key to `/run/containerd/certs.d/k8s-registry-client.pem`, which only
root can read, and chalkd restarts the unit when it renews the certificate. Before the node has a
certificate, no `hosts.toml` names one, and a host that asks for it refuses the pull. For a
`Registry` with `insecure`, containerd uses neither `ca` nor `clientCertificate`.

`/lib/modules` leads to the image's module tree, so a DaemonSet that mounts it by `hostPath` reads
the modules without the store. Programs in `chalkos.k8s.hostTools` are linked into `/usr/bin` and
`/usr/sbin`, for operators that run them in the host's mount namespace through `nsenter`.

## The cluster registry serves images from the control planes

A `ClusterRegistry` document runs a registry on the nodes whose static addresses its endpoints
name, every control plane among them, for clusters that cannot reach the registries their images
come from. containerd on every node pulls the images of the mirrored hosts from it first. A node
whose static address is `192.0.2.12`, with a `ClusterRegistry` of the endpoints `fd00::11` and
`192.0.2.12` that mirrors `docker.io`, and a `Mirror` of `docker.io` at `https://mirror.example`,
gets this `docker.io/hosts.toml`:

```toml
server = "https://registry-1.docker.io"

[host."https://192.0.2.12:5000/v2/docker.io"]
  capabilities = ["pull", "resolve"]
  override_path = true
  ca = "/run/chalkos/node/cluster-ca.pem"
  client = "/run/containerd/certs.d/k8s-registry-client.pem"

[host."https://[fd00::11]:5000/v2/docker.io"]
  capabilities = ["pull", "resolve"]
  override_path = true
  ca = "/run/chalkos/node/cluster-ca.pem"
  client = "/run/containerd/certs.d/k8s-registry-client.pem"

[host."https://mirror.example"]
  capabilities = ["pull", "resolve"]
```

The node serves `192.0.2.12`, so that endpoint comes first, then the others in the order of
`endpoints`, then the `Mirror`'s, then the host. containerd verifies the endpoints by the cluster
CAs in `/run/chalkos/node`, which chalkd keeps current, and presents the node's certificate, which
`k8s-registry-mirrors` writes from its credentials. The image's rule on `endpoints` refuses a
control plane whose static addresses the endpoints do not name:

```text
the control plane cp1 serves the cluster registry, but the ClusterRegistry's endpoints name none of its static addresses (10.0.0.11); add one of them to the endpoints and apply the config to every node
```

The registry is `chalkos-k8s-registry`: distribution's registry handlers with its filesystem
storage. It runs as `k8s-registry.service` under its own user, ID 333, without capabilities, and
keeps the images in `/var/lib/k8s-registry`. The output `k8s-registry` renders its port and its
firewall table on serving nodes alone, and the unit does not start without them. The unit is
ready once the registry listens, and it starts before the kubelet, so containerd's first pulls of
the control plane's images find it serving. A change of a `Volume` mounted at or above
`/var/lib/k8s-registry` restarts the unit, since systemd hands a new file system to the registry's
user only as the unit starts.

The registry holds each image below its host's name: `docker.io/library/nginx` lives at
`<endpoint>:5000/docker.io/library/nginx`. containerd's `override_path` makes the endpoint's path,
`/v2/docker.io`, the root of the registry API it asks, so one registry serves every mirrored
host. [Kubernetes certificates](certificates.md#the-cluster-registry-checks-each-request-against-the-nodes-trust)
describes who may read and write.

Nothing copies images between the endpoints, and nothing deletes images on its own. An admin
pushes each image to every endpoint. `chalkctl k8s registry-delete` deletes an image's manifest
and its tags on every serving node, and `chalkctl k8s registry-gc` runs distribution's mark and
sweep on each, which frees the blobs no manifest references and keeps untagged manifests:

```text
$ chalkctl k8s registry-gc --cluster lab
registry-gc registry-gc on cp1                                  OK  freed 2212725 bytes
registry-gc registry-gc on w1                                   OK  serves no cluster registry
cp1: freed 2212725 bytes
w1: serves no cluster registry
```

While a collection runs, the registry serves reads and refuses writes with 503, so no upload lands
in the middle of a sweep. A push whose layers went up before the collection and whose manifest
comes after it fails, and is pushed again. A second collection asked for while one runs gets 409.
A collection runs to its end even when its client goes away. The hooks of these operations reach
the registry through its socket, `/run/k8s-registry/registry.sock`, which serves reads, deletions
of manifests by digest and collections to the registry's group alone. They read from the node's
output `k8s-registry` whether it serves the registry, because systemd removes the socket whenever
the registry stops.
[Serve images from the cluster registry](../k8s/cluster-registry.md) gives the steps.

## Pods pull private images with node credentials

A `Registry` document with `username` and `password` gives every pod on the node the images of its
host, without `imagePullSecrets`:

```yaml
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: ghcr}
spec:
  host: ghcr.io
  username: robot
  password: {secretRef: {name: registry, key: token}}
```

The kubelet runs `chalkos-k8s credential-provider` as its image credential provider. It asks the
provider for the credentials of an image's host and hands them to containerd as it hands over
those of a pull secret. The kubelet names Docker Hub `docker.io`. An IPv6 host needs its port,
`443` included, because the kubelet reads a bracketed address without a port as a glob character
class.

`k8s-registry-credentials.service` writes the provider's configuration and the credentials to
`/run/k8s/credential-provider/`, readable by root alone. A node without a `Registry` that has
credentials runs the kubelet without a credential provider. When the unit fails, the kubelet still
starts and pulls without the node's credentials.

The kubelet reads the provider's configuration when it starts and keeps each answer for 5 minutes.
A change of a `Registry`, or of a password it references, therefore restarts both
`k8s-registry-credentials.service` and `kubelet.service`. The restart empties that cache, and
running pods keep running.

### A mirror receives the credentials of its registry

containerd sends the credentials the kubelet gives it for an image's registry to every endpoint of
a `Mirror` that asks for credentials. This holds for credentials from the node's `Registry` and
from an `imagePullSecret` alike, because the kubelet passes them without the host they belong to.
In other words, a mirror of an authenticated registry receives that registry's credentials, and an
`http://` endpoint, allowed by an `insecure` `Registry` of its host, receives them over plain HTTP.
chalkd pulls OS images through the same `Mirror` documents but sends each host only its own
credentials, as [Pull through a mirror](https://chalkos.dev/operate/registries/#pull-through-a-mirror)
describes. The cluster registry drops the credentials containerd sends it, as it authenticates by
certificate.

## Limits

- A node keeps its type, provider ID, labels and taints once it holds Kubernetes materials. A new
  type needs a reinstall, and kubectl changes labels and taints.
- Node credentials hold for every pod on the node, in every namespace. Images that only some
  workloads may read need an `imagePullSecret` in their namespace.
- A mirror of an authenticated registry receives that registry's credentials on container pulls,
  so it needs the trust the registry has.
- The endpoints of the cluster registry do not copy images to each other. An endpoint that missed
  a push lacks the image until it is pushed again.
- containerd mirrors whole hosts, so the cluster registry cannot mirror some repositories of a host
  alone.
- An endpoint of the cluster registry is a node's static address, which its node certificate
  names, so a VIP cannot be one.
- The node's noexec mounts bind the node's processes, not pods: runc mounts a pod's `hostPath`
  volumes with flags of its own, as
  [Mount options](https://chalkos.dev/reference/image-layout/#mount-options) describes. Restricting
  what pods mount is the job of Pod Security admission.

## Related pages

- [The control plane](control-plane.md): the static pods, the bring-up, the joins and the add-ons.
- [Kubernetes networking](networking.md), [Kubernetes certificates](certificates.md) and
  [Kubernetes upgrades](upgrades.md).
- [Configure Kubernetes](../k8s/configure.md) and
  [Serve images from the cluster registry](../k8s/cluster-registry.md) for the tasks.
- [Kinds](../reference/kinds.md) for every field of the k8s kinds.
- [Write a flavor out of tree](https://chalkos.dev/build/write-a-flavor/): the pattern of agent,
  hooks and grants this flavor follows.
