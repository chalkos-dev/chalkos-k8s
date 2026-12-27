---
title: "Configure Kubernetes"
description: "Set the cluster's settings, each node's labels, taints and flags, the pod network and your own add-ons"
---

# Configure Kubernetes

This page is for an operator who sets how Kubernetes runs on the cluster's nodes. Four kinds of
`k8s.chalkos.dev/v1alpha1` hold the settings: `Cluster` for what every node shares, `Node` for one
node, `Flannel` for the pod network and `Addon` for objects the control planes apply. An `Endpoint`
of chalkos's core kinds holds the API server's address. At the end the nodes run with your
settings, delivered with the rest of their config by `chalkctl config apply`.

The `Cluster` document of a cluster of one control plane at `10.0.0.11`, the one of
[`examples/control-plane.yaml`](https://github.com/chalkos-dev/chalkos-k8s/blob/main/examples/control-plane.yaml),
names the endpoint and the images, and leaves every other field to its default:

```yaml title="cluster/cluster.yaml"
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
```

[k8s kinds](../reference/kinds.md) lists every field of the four kinds.

The images of the `Cluster` document must suit the kubelet that the node's image carries. The image
directory's `flavor-facts.json` names that kubelet's release, with the image's CNI:

```console
$ jq . images/k8s-1-37-metal/flavor-facts.json
{
  "cni": "flannel",
  "kubernetes": "1.37.3"
}
```

An image that a registry holds carries the release in its manifest's annotation
`dev.chalkos.k8s.version`. On a running node, `chalkctl status` shows it in the line
`versions: API server 1.37.3, kubelet 1.37.3`. The tags of `apiServer`, `controllerManager`,
`scheduler` and `proxy` must stay within the
[skew policy](#keep-the-versions-within-the-skew-policy) of that release.
`examples/control-plane.yaml` holds a set of references, pinned by digest, that `nix flake check`
checks against the newest release's image. Start from it when the image comes from the same
chalkos-k8s revision.

## Before you begin

You need the workstation that chalkos's
[Set up your workstation](https://chalkos.dev/operate/workstation/) describes, and the decisions of
[Plan a cluster](plan.md). Changes reach a running node with `chalkctl config apply`, as
[Change a node's config](https://chalkos.dev/operate/change-config/) describes, which needs the
secrets file.

## Write the Cluster document

Put the `Cluster` document into the files every node gets. Every node of a cluster holds the same
`Cluster` and `Flannel` specs, and at most one document of each kind; chalkctl refuses cluster
files that break this with `the nodes' Cluster documents differ; every node of a cluster holds
the same Cluster spec` or `a node holds more than one Cluster document`. A node whose config holds a
`Node` document and no `Cluster` document refuses it with `no Cluster: the config of a node whose
image runs Kubernetes holds one Cluster document`. The `Cluster` document's fields fall into
groups:

| Fields | Set | Default |
| --- | --- | --- |
| `endpoint` | The `Endpoint` of the API server, the cluster endpoint, and its port | required |
| `images` | The images of the control plane, kube-proxy, CoreDNS, the pod sandbox and flannel | required |
| `domain` | The cluster's DNS domain, a lower-case DNS name without a trailing dot; fixed once the cluster exists | `cluster.local` |
| `ipFamilies`, `podCIDRs`, `serviceCIDRs`, `dnsIPs` | The address families, their pod and service ranges and the cluster DNS address of each; fixed once the cluster exists | IPv4, `10.244.0.0/16`, `10.96.0.0/12`, the 10th address of the service range |
| `nodeCIDRMaskSizes` | The prefix length of each node's part of the pod range | 24 for IPv4, 64 for IPv6 |
| `nodeIP` | The subnets nodes without a fixed address pick theirs from, and how long a node waits for it at boot | any global unicast address, 300 seconds |
| `vip` | The `Endpoint` whose addresses are the VIPs the control planes hold, and how they are announced | none |
| `allowSchedulingOnControlPlanes` | Whether workloads may run on control planes; fixed once a node holds Kubernetes materials | `false` |
| `serviceAccount.maxTokenExpirationSeconds` | The longest lifetime of a service-account token the API server issues, from 3600 to 2^32 | 3600 |
| `extraArgs` | Extra flags of etcd, the API server, the controller-manager and the scheduler | none |

[Plan a cluster](plan.md) covers the endpoint, the VIP and the address families. The sections
below cover the `Endpoint` documents, the images, scheduling and the extra flags.

## Write the Endpoint documents

The `Cluster` document holds no address of the API server. An `Endpoint` document of chalkos's core
kinds does, with the ports behind it, and `spec.endpoint` and `spec.vip` reference it with
`endpointRef`. Put it into the files every node gets, beside the `Cluster` document. Every node of
a cluster holds the same `Endpoint` documents: `chalkctl validate` names each pair of nodes whose
`Endpoint` of the same name differs, and `chalkctl config apply` refuses to deliver to a node that
disagrees with another node of the cluster.

A cluster of a single control plane at `192.0.2.11`, without a VIP, references the `Endpoint` from
`spec.endpoint` alone:

```yaml title="cluster/endpoints.yaml"
apiVersion: chalkos.dev/v1alpha1
kind: Endpoint
metadata: {name: api}
spec:
  addresses: [192.0.2.11]
  ports:
    - {name: apiserver, port: 6443}
    - {name: chalkd, port: 50000}
```

```yaml title="cluster/cluster.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  images:
    # The images block of the example at the top of this page.
```

`spec.endpoint` names the port of the API server; the cluster's URL is
`https://192.0.2.11:6443`. A cluster behind a VIP references the same `Endpoint` from `spec.vip`
too, as in [Run a highly available control plane](ha-control-plane.md), and its first address must
then be one of the VIPs. With a `host`, such as `k8s.example.com`, the URL names the host, and the
API server's certificate holds the host and every address, as
[Choose the cluster endpoint](plan.md#choose-the-cluster-endpoint) explains. A reference to an
`Endpoint` the config lacks, or to a port the `Endpoint` lacks, is refused, such as with:

```text
Endpoint "api" has no port "apiserver"; its ports are chalkd
```

Changing an `Endpoint`'s addresses or ports is a config change like any other. The nodes restart
their Kubernetes components with it, and every kubeconfig that names the old URL needs issuing
again.

## Name the images of the components

The node's image fixes the kubelet, containerd and the CNI plugins. The `images` block of the
`Cluster` document names every other image the cluster runs, so a control-plane release changes
with the config. Every field is required:

| Field | Image | Tag |
| --- | --- | --- |
| `apiServer` | `kube-apiserver` | a Kubernetes version |
| `controllerManager` | `kube-controller-manager` | a Kubernetes version |
| `scheduler` | `kube-scheduler` | a Kubernetes version |
| `proxy` | `kube-proxy`; an image whose `chalkos.k8s.kubeProxy.enable` is `false` has no such field | a Kubernetes version |
| `etcd` | etcd, which control planes run | any |
| `coredns` | CoreDNS, the cluster DNS | any |
| `pause` | the pod sandbox, which containerd runs for every pod | any |
| `flannel` | flannel, on an image whose CNI is flannel; an image whose `chalkos.k8s.cni.provider` is `none` has no such field | any |

Each field is one image reference, used as written. A reference names its registry, its
repository, and a tag, a digest or both, such as
`registry.k8s.io/kube-apiserver:v1.37.3@sha256:<digest>`. chalkos-k8s adds no default registry. With
a digest, containerd pulls the image by its digest, and the tag labels it.

`crane digest <ref>` or `skopeo inspect --format '{{.Digest}}' docker://<ref>` prints the digest of
a reference. Nothing offline checks that a tag and a digest agree.

A reference with a tag and no digest is valid, but `chalkctl validate`, `config apply`, `install`
and `upgrade` warn of it, because each node pulls whatever the tag points to when it pulls, so two
nodes may run different images under one reference:

```text
warning: node cp1: Cluster "default": images.proxy: registry.k8s.io/kube-proxy:v1.37.3 names a tag but no digest, so nodes pull whatever the tag points to when they pull; pin it as registry.k8s.io/kube-proxy:v1.37.3@sha256:<digest>
```

containerd pulls the images when the static pods, the add-ons and the pods need them, through the
`Registry` and `Mirror` documents. A cluster without internet access serves them from a mirror, as
chalkos's [Registries and mirrors](https://chalkos.dev/operate/registries/) describes, or from its
control planes, as [Serve images from the cluster registry](cluster-registry.md)
describes.

### Keep the versions within the skew policy

The tags of `apiServer`, `controllerManager`, `scheduler` and `proxy` name their Kubernetes
version, `v<major>.<minor>.<patch>` with an optional suffix such as `-rc.1`. The node compares them
with each other and with the release of its image's kubelet, by the
[Kubernetes version skew policy](https://kubernetes.io/releases/version-skew-policy/). All four
must be of the kubelet's major version, and the node compares minor versions alone, so patch
releases may differ:

| Image | Allowed versions |
| --- | --- |
| `apiServer` | no older than the kubelet, at most three minors newer |
| `controllerManager`, `scheduler` | no newer than `apiServer`, at most one minor older |
| `proxy` | no newer than `apiServer`, at most three minors older than it |

The node checks a config against its image's kubelet when it renders the config, so a config
delivered while a new image is staged must suit the staged image's kubelet too, which that image
checks. The refusals name the field after `the Kubernetes cluster the documents give: Cluster
"default":`, such as:

```text
images.apiServer: v1.36.0 is older than the image's kubelet 1.37; a kubelet must not be newer than the API server, so upgrade the control plane first
images.apiServer: v1.41.0 is 4 minors newer than the image's kubelet 1.37; a kubelet may be at most three minors older than the API server, so upgrade the nodes' images first
images.scheduler: v1.38.0 is newer than images.apiServer v1.37.3; it must not be newer than the API server
images.proxy: v1.36.0 is 4 minors older than images.apiServer v1.40.0; kube-proxy may be at most three minors older
```

A node sees its own config and image alone. `chalkctl config apply` also checks the API server
against the versions every node of the cluster runs, through the flavor's plan hook, and runs a
change of the API server control planes first, as [Upgrade Kubernetes](upgrade-kubernetes.md)
describes.

A reference of these four fields without a version tag, such as one by digest alone, fails the
schema, which `chalkctl validate` checks:

```text
'registry.k8s.io/kube-apiserver:latest' is not valid versioned-image-reference: this image names its version in its tag, as registry.example/app:v1.2.3, optionally followed by @sha256:<digest>; a reference by digest alone or with another tag has no version
```

A change of any image restarts the kubelet and `k8s-prepare.service`, which writes the static pods,
and the control planes apply the add-ons again. A change of `pause` also restarts containerd, whose
running containers keep running; pods started after it get the new sandbox.

## Give a node its type, labels and taints

Each node's config holds one `Node` document, usually in the node's own file. Here a worker `w1`
serves storage: its label attracts the storage system's replicas, and its taint keeps other
workloads off.

```yaml title="nodes/w1.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec:
  type: worker
  labels: {node.kubernetes.io/storage: ssd}
  taints: [{key: dedicated, value: storage, effect: NoSchedule}]
```

`type` is `controlplane` or `worker`, and it is fixed once the node holds Kubernetes materials. A
node refuses a change with:

```text
the config changes the node's type from "worker" to "controlplane"; a node keeps its type once it holds Kubernetes materials, so keep it, or reinstall the node as a controlplane
```

A taint's `effect` is `NoSchedule`, `PreferNoSchedule` or `NoExecute`, and its `value` may be left
out.

Label keys and values, and taint keys and values, follow the Kubernetes syntax for labels. A key is
a name of at most 63 characters with an optional DNS subdomain prefix, such as `example.com/rack`.
A value is empty or at most 63 letters, digits, `-`, `_` and `.`, starting and ending with a letter
or digit. The node refuses any other at `config apply`, as the kubelet would not start with it:

```text
invalid Kubernetes settings:
- Node: label "example.com/rack": value "row 4": a valid label must be an empty string or consist of alphanumeric characters, '-', '_' or '.', and must start and end with an alphanumeric character (e.g. 'MyValue',  or 'my_value',  or '12345', regex used for validation is '(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])?')
```

The kubelet sets the labels on its own node, so the labels it may set limit yours. In the
`kubernetes.io` and `k8s.io` namespaces it sets only labels under `kubelet.kubernetes.io/` and
`node.kubernetes.io/`, and a short list of well-known labels. The node refuses any other, such as a
`node-role.kubernetes.io/` label, with:

```text
invalid Kubernetes settings:
- Node: label "node-role.kubernetes.io/storage": the kubelet sets labels in the kubernetes.io and k8s.io namespaces on its own node only under kubelet.kubernetes.io/ and node.kubernetes.io/ or from the list kubernetes.io/hostname, topology.kubernetes.io/zone, topology.kubernetes.io/region, failure-domain.beta.kubernetes.io/zone, failure-domain.beta.kubernetes.io/region, beta.kubernetes.io/instance-type, node.kubernetes.io/instance-type, kubernetes.io/os, kubernetes.io/arch, beta.kubernetes.io/os, beta.kubernetes.io/arch
```

A control plane labels its own Node `node-role.kubernetes.io/control-plane` through the API
server, so `kubectl get nodes` shows the role.

The kubelet applies the labels and taints when it registers its node, the first time the node
joins, and nothing changes the Kubernetes node after that but a control plane's
`node-role.kubernetes.io/control-plane` label. So `labels` and `taints` are fixed once the node
holds Kubernetes materials, and a node refuses a delivery that changes them:

```text
the config changes the node's labels; the value applies when the node registers with the cluster, so changing it on a running node changes nothing; change the Node object with kubectl label instead, or reinstall the node
```

Change the labels and taints of a registered node with kubectl, and keep its `Node` document as it
is:

```sh
kubectl label node w1 node.kubernetes.io/storage=nvme --overwrite
kubectl taint node w1 dedicated=storage:NoSchedule-
```

A reinstall registers the node again with the labels and taints of its `Node` document.

The `Node` document also holds the node's own address settings, `nodeIP`, and on a control plane
the interface it holds the VIP on, `vip.interface`. [Kubernetes networking](../how-it-works/networking.md)
explains both.

## Run workloads on control planes

A control plane registers with the taint `node-role.kubernetes.io/control-plane:NoSchedule`, so
only pods that tolerate it run there. Set `allowSchedulingOnControlPlanes` before the cluster's
bring-up to leave the taint off the control planes, as for a cluster whose nodes are all control
planes:

```yaml title="cluster/cluster.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  allowSchedulingOnControlPlanes: true
  images:
    # The images block of the example at the top of this page.
```

The taint is part of the control plane's registration, so `allowSchedulingOnControlPlanes` is fixed
once a node holds Kubernetes materials. Every node gets the same `Cluster` document, so every
running node refuses a delivery that changes it:

```text
the config changes allowSchedulingOnControlPlanes; the value applies when the node registers with the cluster, so changing it on a running node changes nothing; add or remove the node-role.kubernetes.io/control-plane:NoSchedule taint with kubectl taint instead, or reinstall the node
```

On a running cluster, keep the setting and remove or add the taint with kubectl:

```sh
kubectl taint node cp1 node-role.kubernetes.io/control-plane:NoSchedule-
kubectl taint node cp1 node-role.kubernetes.io/control-plane:NoSchedule
```

## Add flags to the control plane's components

`extraArgs` of the `Cluster` document adds flags to etcd, the API server, the controller-manager
and the scheduler, each a map of flags named without their leading dashes:

```yaml title="cluster/cluster.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  extraArgs:
    # NodePort services take ports from a smaller range.
    kube-apiserver: {service-node-port-range: 30000-31000}
    # etcd may grow to 8 GiB.
    etcd: {quota-backend-bytes: "8589934592"}
  images:
    # The images block of the example at the top of this page.
```

The components take the flags on every control plane. A flag chalkos-k8s also sets takes your
value, unless chalkos-k8s protects it. A flag's name holds letters, digits, `_`, `.` and `-`, and
starts with a letter or digit. [The control plane](../how-it-works/control-plane.md) explains the
flags chalkos-k8s sets.

Every API server flag chalkos-k8s sets is protected, also when spelt with `_` for `-`, apart from
`kubelet-preferred-address-types`, `profiling` and `tls-min-version`.
`enable-admission-plugins` adds its plugins to chalkos-k8s's `NodeRestriction`, and
`disable-admission-plugins` must not name `NodeRestriction` or `ValidatingAdmissionPolicy`.

Of the other components' flags, chalkos-k8s protects those that decide who the component is and
whom it trusts:

- every etcd flag it sets, apart from `listen-metrics-urls` and `snapshot-count`. They give the
  member its name, data directory, addresses, initial cluster, certificates and CAs;
- the controller-manager's kubeconfigs, CAs and service-account key,
  `use-service-account-credentials`, and the `cluster-signing-*` flags, which name the CAs that
  sign certificates, apart from `cluster-signing-duration`;
- the scheduler's kubeconfigs.

[Protected flags](../reference/kinds.md#protected-flags) lists every one. The node refuses a
protected flag. `chalkctl config apply` then fails with `output k8s-cluster: its renderer failed`
and gives the command that shows the renderer's journal,
`chalkctl logs <node> --unit=chalkos-render-k8s-cluster-<n>.service`. The journal names the flag:

```text
the Kubernetes cluster the documents give: Cluster "default": extraArgs: kube-apiserver --authentication-config is set by chalkos and cannot be overridden
```

The node also refuses some flags chalkos-k8s does not set. The API server does not start with some
of them next to chalkos-k8s's flags, and others undo a protected flag, such as etcd's
`config-file`, next to which etcd ignores every other flag. The refusal names the flag, the flag it
conflicts with and the reason:

```text
the Kubernetes cluster the documents give: Cluster "default": extraArgs: kube-apiserver --admission-control conflicts with --enable-admission-plugins: chalkos sets --enable-admission-plugins, and the API server refuses this flag next to it; give further plugins in enable-admission-plugins, which adds them to chalkos's
```

The control plane's pods mount the certificates and kubeconfigs that `k8s-prepare.service`
writes, and etcd's pod its data directory. A flag that names a file of your own, such as an audit
policy or a webhook's configuration, finds no file to read.

The other flags of etcd, the controller-manager and the scheduler take your value. Set these with
care, because a wrong value breaks the control plane or the pod network:

| Component | Flag | What to keep |
| --- | --- | --- |
| etcd | `listen-metrics-urls` | `http://127.0.0.1:2381` among the URLs, or `http://[::1]:2381` where IPv6 is the primary family. `http://0.0.0.0:2381` and `http://[::]:2381` include them. The kubelet checks etcd there and restarts it when nothing answers. |
| etcd | `force-new-cluster` | Unset. It removes every other member from etcd at each start. All control planes share the `Cluster` document, so in a healthy cluster each of them would become a cluster of its own. To make the last control plane left etcd's only member, use [`chalkctl k8s etcd-recover`](ha-control-plane.md#recover-from-the-last-control-plane), which starts etcd with the flag once and refuses while `extraArgs` sets it. |
| controller-manager, scheduler | `bind-address`, `secure-port` | An address that includes `127.0.0.1`, such as `0.0.0.0`, and the default port. The kubelet checks both components there and restarts them when nothing answers. |
| controller-manager, scheduler | `leader-elect` | `true` with more than one control plane, so that one instance works at a time. |
| controller-manager | `allocate-node-cidrs` | `true` with flannel, which takes each node's pod range from its Node. |
| controller-manager | `cluster-cidr`, `service-cluster-ip-range`, `node-cidr-mask-size-ipv4`, `node-cidr-mask-size-ipv6` | Unset. `podCIDRs`, `serviceCIDRs` and `nodeCIDRMaskSizes` of the `Cluster` document set the ranges for every component. |
| controller-manager | `controllers` | `*` in the list, which replaces chalkos-k8s's `*,-bootstrapsigner,-tokencleaner`. Without `*`, only the controllers you name run. |
| scheduler | `config` | Unset. Next to it the scheduler ignores `kubeconfig` and `profiling`, and no file of yours reaches its pod, so it does not start. |

## Add flags to a node's kubelet

`kubeletExtraArgs` of a node's `Node` document adds flags to that node's kubelet:

```yaml title="nodes/w1.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec:
  type: worker
  labels: {node.kubernetes.io/storage: ssd}
  taints: [{key: dedicated, value: storage, effect: NoSchedule}]
  kubeletExtraArgs: {max-pods: "200"}
```

The kubelet's configuration is the same on every node and comes from the cluster. Its flags come
last on the kubelet's command line, so they override that configuration. chalkos-k8s refuses the
flags it sets itself. They give the kubelet its configuration, credentials, credential provider,
certificates and static pods. They also set the node's name, addresses, provider ID, labels and
taints, and who may use the kubelet's API.
[Protected flags](../reference/kinds.md#kubelet) lists them.

A refused flag names its replacement where there is one:

```text
the Kubernetes cluster the documents give: Node "default": kubeletExtraArgs: --register-with-taints is set by chalkos and cannot be overridden; give the node's labels and taints in the Node document's labels and taints
```

A kubelet flag's name and value hold no whitespace, quotes, control characters or backslashes,
because the flags reach the kubelet through an environment file that systemd splits at whitespace
and strips quotes from. A flag that needs a list separated by spaces is refused:

```text
the Kubernetes cluster the documents give: Node "default": kubeletExtraArgs: --eviction-hard="memory.available<500Mi nodefs.available<10%": the kubelet's flags cannot hold whitespace, quotes, control characters or backslashes
```

## Choose how clients authenticate to the API server

The API server accepts client certificates of the cluster's Kubernetes CA and service-account
tokens. chalkos-k8s writes the API server's authentication configuration and protects the
`authentication-config` flag that names it.

chalkos-k8s has no way to add an OIDC issuer or another authenticator today. The API server refuses
the `oidc-*` flags next to an authentication configuration, so the node refuses them in
`extraArgs.kube-apiserver`:

```text
the Kubernetes cluster the documents give: Cluster "default": extraArgs: kube-apiserver --oidc-issuer-url conflicts with --authentication-config: chalkos configures authentication through --authentication-config, and the API server refuses oidc-* flags next to it; chalkos sets no other authenticator; grant narrower access with RBAC
```

For access narrower than `cluster-admin`, bind users and groups to roles with RBAC.
[Give someone access to the Kubernetes API](kubeconfig.md#give-someone-access-to-the-kubernetes-api)
describes the kubeconfigs chalkctl issues.

## Set the pod network's MTU and VXLAN sources

On images that run flannel, a `Flannel` document in the files every node gets sets two things:

```yaml title="cluster/flannel.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Flannel
metadata: {name: default}
spec:
  # Nodes accept the pod network's VXLAN traffic only from the nodes' own addresses.
  vxlanSourceSubnets: [192.168.1.0/24]
  mtu: 1480
```

- `vxlanSourceSubnets` lists the ranges flannel's VXLAN traffic must come from, at least one of
  each family. Without it, nodes accept VXLAN from any source. Set it to the ranges your nodes live
  in.
- `mtu` is the MTU of the network between the nodes. Flannel's VXLAN devices and the pods get 50
  less. Without it, flannel takes the MTU of the interface that holds the node's address. Set it
  when that interface's MTU says nothing of the network between the nodes, such as a dummy
  interface that holds the address, or when a tunnel carries the nodes' traffic.

A node refuses a config whose own address lies outside the VXLAN sources, since the other nodes
would drop its traffic. With `vxlanSourceSubnets: [192.168.2.0/24]`, a typo for the nodes'
`192.168.1.0/24`, every node refuses it, such as `w1`:

```text
invalid Kubernetes settings:
- Node: nodeIP.addresses: the node's address 192.168.1.14 is outside vxlanSourceSubnets 192.168.2.0/24, from which alone the other nodes take VXLAN
```

It also refuses a source range that overlaps the pod or service ranges, and an MTU that leaves pods
less than IPv4's minimum of 576, or IPv6's 1280 when the cluster uses IPv6.

## Apply your own objects with Addon documents

An `Addon` document holds Kubernetes objects that the control planes apply after chalkos-k8s's own
add-ons. This one creates a namespace and lets the group `team-a` read what runs in it:

```yaml title="cluster/apps.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Addon
metadata: {name: apps}
spec:
  objects:
    - apiVersion: v1
      kind: Namespace
      metadata: {name: apps}
    - apiVersion: rbac.authorization.k8s.io/v1
      kind: RoleBinding
      metadata: {name: team-a-view, namespace: apps}
      roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: view}
      subjects: [{apiGroup: rbac.authorization.k8s.io, kind: Group, name: team-a}]
```

A node's config may hold several `Addon` documents, each with its own name. The control planes
apply the objects with server-side apply, each document's objects in their order and the documents
in the order of their names. They apply them at bootstrap, at every start of `k8s-agent.service`
and after every delivery that changes them; a worker applies none.

- `Addon` is a withheld kind: its documents stay out of `/run` and reach only `k8s-agent.service`,
  as its credentials, so the objects may include Secrets. The file may sit among the files every
  node gets.
- An object you remove from an `Addon` document stays in the cluster. Delete it with kubectl.
- The control planes apply the objects as field manager `chalkd` and take over fields that others
  changed, so a change made with kubectl to such an object is undone at the next apply.

## Pull private images with the nodes' credentials

A `Registry` document gives every node the credentials of a private registry. The kubelet then
pulls that registry's images for every pod on the node without `imagePullSecrets`. chalkos's
[Registries and mirrors](https://chalkos.dev/operate/registries/#give-the-nodes-the-registrys-credentials)
describes the document. Keep credentials that only some workloads may use in their namespaces' pull
secrets instead.

## Deliver the change

Check the config of every node, then deliver it to the cluster's nodes:

```sh
chalkctl validate
chalkctl config apply --cluster <cluster> --secrets=<cluster>.age
```

`chalkctl config apply` leaves alone a node that runs its config already. A change of the API
server's image goes control planes first, each on trial until it serves with the new config, as
[Upgrade Kubernetes](upgrade-kubernetes.md) describes. Each node restarts what the change affects:

| Change | Units |
| --- | --- |
| What the output `k8s-cluster` renders from the `Cluster`, `Flannel`, `Node` and `Endpoint` documents and the node's `Host`, `Network` and `Volume` documents | `k8s-prepare.service` and `kubelet.service`; `k8s-agent.service` and `k8s-vip.service` |
| `Node` document's spec | `k8s-controlplane.service` too, which opens the control plane's ports by the node's type |
| `images.pause` | `k8s-containerd-config.service` and `containerd.service` too |
| `Addon` documents | none; `k8s-agent.service` reloads and the control planes apply the objects again |

On a control plane the kubelet then restarts only the static pods that the change affects. A
component's flag or image restarts that component. A change of the cluster endpoint, the VIPs or the
node's addresses that changes a name or an address in the certificates needs new ones, so it
restarts etcd, the API server, the controller-manager and the scheduler. If `k8s-prepare.service`
failed, its next run that succeeds restarts all four too, whatever changed.
[Kubernetes certificates](../how-it-works/certificates.md#a-control-plane-issues-its-certificates-at-every-boot)
explains why.

A node that holds Kubernetes materials refuses a config that changes `ipFamilies`, `podCIDRs`,
`serviceCIDRs`, `dnsIPs` or `domain`, or the node's `type`, and names what the change takes. The
service account issuer and every service's DNS name follow the domain.

## Check that it worked

`chalkctl status` shows each node's Kubernetes section. On a control plane, `control plane: current`
means its static pods run with the flags and files the node holds now and are Ready, and its API
server and etcd serve the current certificates. `control-plane pods current` means its API server,
controller-manager, scheduler and etcd run the images the `Cluster` document names and are Ready.
These are the lines of a control plane of chalkos-k8s's end-to-end test:

```text
kubernetes: control plane, bootstrapped
node ready: True
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
control plane: current
etcd: voter, leader, cluster 8138989705488bf0
```

kubectl shows what reached Kubernetes. The labels and taints of a node, and the objects of the
`Addon` above:

```sh
kubectl --kubeconfig kubeconfig get node w1 --show-labels
kubectl --kubeconfig kubeconfig describe node w1
kubectl --kubeconfig kubeconfig get rolebinding -n apps
```

After a change of `extraArgs`, the line `control plane` says for example
`kube-scheduler runs with flags the node replaced` until the kubelet has restarted the component.
The component's pod shows the flags it runs with, here the scheduler's on `cp1`:

```sh
kubectl --kubeconfig kubeconfig -n kube-system get pod kube-scheduler-cp1 \
  -o jsonpath='{.spec.containers[0].command}'
```

A component that does not start with an extra flag shows in its control plane's status and in the
kubelet's journal, `chalkctl logs cp1 --unit=kubelet.service`.
[Troubleshoot Kubernetes](troubleshooting.md) covers further symptoms.

## What next

- [Run a highly available control plane](ha-control-plane.md).
- [Upgrade Kubernetes](upgrade-kubernetes.md) to a new release.
- chalkos's [Change a node's config](https://chalkos.dev/operate/change-config/) covers previews,
  refusals and the services a change restarts.
- [How Kubernetes runs on a node](../how-it-works/overview.md) explains what runs on each node, and
  [The control plane](../how-it-works/control-plane.md) what the control plane applies.
