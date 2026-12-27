---
title: "The control plane"
description: "How a control plane runs etcd and its components as static pods, how chalkctl config apply brings a cluster up, how control planes join and leave etcd, how the last one recovers it, and how the agent applies the add-ons"
---

# The control plane

Every control plane runs etcd, the API server, the controller-manager and the scheduler as static
pods. `chalkctl config apply` brings a new cluster up through the flavor's descriptor: the first
control plane initialises etcd, and the others join it on their own. A healthy control plane
reports these lines in its section of `chalkctl status`, here from the lab of the end-to-end
tests:

```text
kubernetes: control plane, bootstrapped
node ready: True
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
control plane: current
etcd: voter, leader, cluster 8138989705488bf0
```

The first line names the node's type and its state. `node ready` is its Node's Ready condition, and
`unknown` until the kubelet has reported since the node's boot. Only on the container platform can
it still be the condition from before a restart, because a container has its host's boot ID.
`versions` gives the release of the API server its config names and of its image's kubelet, and
whether its static pods run the config's images and are Ready. `control plane: current` says that
the static pods run with the flags and files the node holds now and are Ready, and that the API
server and etcd serve the current certificates. `etcd` names the node's part in etcd and the etcd
cluster's ID. A control plane of a cluster with a VIP adds `vip: holder` or `vip: standby`.
[Bringing up a control plane](course/bringing-up-a-control-plane.md), a chapter of the course,
steps through a bring-up and plays the trail of a simulated one.

## The static pods run from /run/k8s

The static pods of etcd, the API server, the controller-manager and the scheduler are manifests in
`/run/k8s/manifests`, where the kubelet picks them up. Two programs render them:

- `k8s-prepare` renders them on a control plane that is an etcd member, from its cluster, its
  addresses and its certificates, at boot and after a delivery that changes the cluster or the
  materials.
- The agent renders them when the node becomes an etcd member, by bootstrap or by join, and again
  when it renews the control plane's certificates or
  [recovers etcd](#etcd-starts-alone-once-to-recover-from-the-last-member). When it starts, and
  about once an hour, it also renders them if one is missing.

Their certificates, keys and kubeconfigs are in `/run/k8s/pki`, on the tmpfs of `/run`, which the
pods mount as `/etc/kubernetes/pki`. The kubelet restarts a pod only when its manifest changed,
which holds a hash of the files the pod mounts. [Kubernetes certificates](certificates.md) explains
when these files change.

etcd keeps its data on VAR in `/var/lib/etcd`. `k8s-controlplane.service` makes the directory at
boot on a node whose `Node` document has the type `controlplane`, and opens the API server's and
etcd's ports there, as
[Kubernetes networking](networking.md#the-control-plane-ports-open-only-on-control-planes)
describes. The agent keeps its own markers in `/var/lib/k8s`: whether the node bootstrapped,
started joining, or left etcd, and the addresses it was pinned to.

## The flags follow kubeadm with a few access choices

The flags of the control plane are close to kubeadm's, with a few choices of chalkos-k8s's own:

- The API server talks to its node's own etcd member only.
- The API server authorises with `Node,RBAC` and admits with `NodeRestriction`.
- The API server's authentication configuration allows anonymous requests only to `/livez`,
  `/readyz` and `/healthz`.
- The API server runs with `--enable-bootstrap-token-auth=false`.
- The API server encrypts Secrets in etcd with the cluster's encryption key.
- The API server caps service-account tokens at `serviceAccount.maxTokenExpirationSeconds` of the
  `Cluster` document, 3600 by default, and runs with
  `--service-account-extend-token-expiration=false`.
- The controller-manager runs without the `bootstrapsigner` and `tokencleaner` controllers,
  because no node joins with a token.
- The controller-manager signs kubelet serving certificates with the kubelet serving CA and the
  requests of every other signer with the Kubernetes CA. The API server verifies kubelets against
  the kubelet serving CA alone.

`extraArgs` of the `Cluster` document adds or overrides flags per component of the control plane:
`etcd`, `kube-apiserver`, `kube-controller-manager` and `kube-scheduler`. `kubeletExtraArgs` of a
node's `Node` document does the same for its kubelet. Each is a map of flags named without their
leading dashes. A name holds letters, digits, `_`, `.` and `-`, and starts with a letter or a
digit. A kubelet flag's name and value hold no whitespace, quotes, control characters or
backslashes.

chalkos-k8s refuses the flags it protects, in either spelling, since the Kubernetes components read
`_` as `-`:

- every API server flag it sets, apart from `kubelet-preferred-address-types`, `profiling` and
  `tls-min-version`, which tune the API server without changing who may do what;
- the API server flags it leaves out on purpose, such as `anonymous-auth`, and those the API server
  refuses next to its own, such as the `oidc-*` flags next to `--authentication-config`;
- a `disable-admission-plugins` that names `NodeRestriction` or `ValidatingAdmissionPolicy`;
- every etcd flag it sets, apart from `listen-metrics-urls` and `snapshot-count`, since the agent
  relies on the member's name, data directory and addresses, and etcd's ports are open to every
  source;
- the kubeconfigs of the controller-manager and the scheduler, and the controller-manager's CAs,
  service-account key, `use-service-account-credentials` and `cluster-signing-*` flags but
  `cluster-signing-duration`;
- flags it does not set that would undo these, such as etcd's `config-file`;
- the kubelet flags that set where it finds its configuration, credentials, certificates and static
  pods, and the node's name, addresses, provider ID, labels and taints.

The API server's `enable-admission-plugins` adds to `NodeRestriction` instead of replacing it.
[Kinds](../reference/kinds.md) lists the protected flags, and
[Configure Kubernetes](../k8s/configure.md) shows how to add flags.

## chalkctl config apply brings the cluster up

A cluster comes up through the `bootstrap` and `join` parts of the flavor's descriptor, which
`chalkctl config apply --cluster <name>` runs before it delivers config. There is no bootstrap
command. The secrets file records whether the cluster was initialized, so chalkctl initialises a
cluster once:

1. For a cluster the secrets file does not record as initialized, chalkctl gives the first control
   plane by name its materials and calls its hook `bootstrap`. The hook asks the agent to
   bootstrap the node and answers once the node serves the cluster as the cluster's health
   expects: its Node Ready, its control-plane pods current and Ready. chalkctl records the etcd
   cluster's ID the hook answers as the cluster's.
2. For a cluster that is recorded, chalkctl checks that the first node reporting an etcd cluster ID
   reports the recorded one, and stops otherwise.
3. Every node that holds no materials then gets them and joins: the control planes one at a time,
   each once the one before is an etcd voter with its Node Ready and its control-plane pods
   current, and the workers five at a time, each once its Node is Ready.

The bring-up of the lab of two nodes in the end-to-end tests prints this:

```text
$ chalkctl config apply --cluster lab
bootstrap lab on cp1
  materials cp1
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its Node is not Ready yet: False"
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its Node is not Ready yet: False"
  bootstrap on cp1: OK "bootstrapped already: etcd cluster 8138989705488bf0"
  store     lab initialized, cluster ID 8138989705488bf0
  materials w1
join w1: joined
cluster: health OK
plan: k8s/plan on cp1 (running image), descriptor sha256:9ef3e33bfb8d…
cp1 runs config c229b231d4dbcd1d22854f8a3be17e68f914920b47a2952811b2493e6d3a7c6f already
cp1: waiting for k8s to serve with the config
cp1: delivered gate components-current on cp1: OK "its components are current"
w1 runs config 501a0b16c6818ed648234281840dda38c343201b32494e21e127fc31897b8f5d already
w1: waiting for k8s to serve with the config
w1: delivered gate components-current on w1: OK "its components are current"
```

[Remove, revoke, bootstrap and join](https://chalkos.dev/reference/orchestration/#remove-revoke-bootstrap-and-join)
describes the engine's side of the bring-up for any flavor.

## The agent bootstraps the first control plane

The sequence shows the bootstrap of a first control plane, cp1.

```mermaid
sequenceDiagram
    participant chalkctl
    participant hook as bootstrap hook on cp1
    participant agent as k8s-agent on cp1
    participant kubelet as kubelet on cp1
    participant api as API server on cp1
    chalkctl->>hook: bootstrap
    hook->>agent: POST /bootstrap
    Note over agent: refuses when a cluster may exist
    agent->>agent: pin its addresses, mark bootstrapped
    agent->>kubelet: static pods with an etcd of one member
    kubelet->>api: start etcd and the API server
    agent->>api: apply the add-ons and Addon objects
    agent-->>hook: applied, etcd cluster ID
    hook-->>chalkctl: OK once Node Ready and pods current
```

The agent pins its addresses and marks the node bootstrapped before it starts anything. It then
renders the static pods with an etcd of one member, waits for the API server, and applies the
add-ons and the objects of the node's `Addon` documents. A failure after the mark never initialises
a second cluster. While the static pods cannot be rendered, the hook answers `RETRY` with the
reason. Its next call after that renders them and starts the control plane, and so does a restart of
the agent or a reboot.

The agent refuses to bootstrap a node that may already belong to a cluster, so the node joins it
instead. It refuses when:

- the node is bootstrapped already, or joined, which the hook answers as `bootstrapped already`;
- it started joining a cluster, or holds etcd's initial cluster of a join;
- it holds etcd data, or has left etcd;
- it finds the cluster's API server answering at the endpoint;
- an API server of another CA answers at the endpoint, as when the node was installed from another
  secrets file.

A refused connection, a timeout or a closed connection at the endpoint reads as no cluster, which
the first bootstrap behind a VIP that no node holds yet needs. The hook answers a refusal with
`RETRY` and its reason, so chalkctl shows why and asks again until its timeout.

## Further control planes join etcd on their own

The agent of every other control plane joins on its own once its node holds materials; there is no
join command. A control plane that is not bootstrapped looks for the cluster at the endpoint. It
finds the etcd members through the mirror pods of etcd that the API server there lists, and that
API server must present a certificate of the cluster's Kubernetes CA. Until it finds them, its
status reads
`waiting for the cluster at https://10.0.0.10:6443; bootstrap only the first control plane of a new cluster`.
The sequence shows a second control plane, cp2, joining.

```mermaid
sequenceDiagram
    participant cp2 as k8s-agent on cp2
    participant api as API server at the endpoint
    participant etcd as etcd members
    cp2->>api: find the etcd members
    cp2->>etcd: check that they form one cluster
    Note over cp2: marks the join, pins its addresses
    cp2->>etcd: add cp2 as a learner
    Note over cp2: starts etcd with the members
    cp2->>etcd: promote cp2 once it caught up
    Note over cp2: renders the control plane, marks the join done
```

A learner receives etcd's data without voting, so a member that is still catching up never counts
toward the quorum. etcd accepts one learner at a time, and the descriptor's join takes the control
planes one at a time. A node that was interrupted resumes from its markers, with its status
`joining the cluster at <endpoint>: <step>`. The join gives up on a promotion that does not
complete within 10 minutes, and tries again. While the agent adds and promotes the member, the
node's delivery check answers `RETRY`, so no delivery restarts the agent in the middle.

## A stale etcd member stops a join

The join stops when etcd has a member of the node's name, or at the node's address, that the node
did not add itself. Such a member belongs to a control plane that was reinstalled without leaving
etcd. The node's status
names it and the command that removes it, such as
`remove it with chalkctl k8s etcd-remove-member --member cp2`. chalkos-k8s never removes that
member on its own, because only the operator knows whether the machine that owned it is gone.

Three operations of `chalkctl k8s` manage the membership while etcd has a quorum:

```text
$ chalkctl k8s etcd-members --cluster lab
etcd-members etcd-members on cp1                                 OK  members: 1
NAME  ID                VOTER  LEADER  HEALTHY  PROBLEM
cp1   2ba6e48b8cf1a0c1  true   true    true
```

- `chalkctl k8s etcd-remove-member --member <name or ID>` removes another node's member, through a
  control plane other than that node.
- `chalkctl k8s etcd-leave --node <node>` takes a control plane out itself: it removes its member
  through the other members, removes its static pods, waits until its etcd stopped, deletes its
  etcd data and marks it as left. `--through-others` removes the member through the other members
  although the node's own member does not answer, as when the node lost its pinned address.

The last two refuse when the voters left would have fewer healthy members than their quorum, and
`etcd-remove-member --ignore-quorum` removes a member anyway. When the member removed leads etcd,
it first hands the leadership to another healthy voter, so that etcd does not stall writes for an
election: the one `--leader` names, or else the first healthy voter by name. If the hand-off
fails, the removal goes ahead and the agent logs why. A node that left joins again only after a
reinstall.

`chalkctl node remove` runs the descriptor's `remove` phase, which drains the node through another
control plane and has a control plane leave etcd before chalkctl retires its name, as
[Kubernetes certificates](certificates.md#a-retired-names-kubelet-can-write-nothing) describes. A
node whose Node never registered has nothing to drain, and the phase goes on without it.

## etcd starts alone once to recover from the last member

An etcd that has lost its quorum accepts no change, so it cannot remove the lost members either.
`chalkctl k8s etcd-recover` starts the last member's etcd once with `--force-new-cluster`, with
which etcd drops every other member when it starts and keeps its data, its member ID and the cluster
ID. The agent of that node does it in the background, because it takes longer than a call of a hook:

1. It checks that etcd has no quorum, that neither another member nor an API server at the cluster's
   endpoint answers, and that `--lost` names exactly the other members. It reads the members from
   the peer port of the node's own etcd, because an etcd that restarted without a quorum serves no
   clients.
2. It stops the node's control plane and checks again that no other member answers.
3. It renders etcd's static pod alone, with the flag, and waits until etcd lists the node as its
   only member, with the same IDs.
4. It stops etcd, renders all static pods without the flag, and waits for etcd again.

etcd runs alone in step 3 because every start with the flag drops all other members. If the API
server ran beside it, another control plane could join, and the next restart of etcd would remove it
again. The static pod with the flag is therefore on disk only while the other three are missing. The
file `/run/k8s/etcd-forced` marks this from before etcd starts with the flag until the agent has
seen it stop. While the file exists, neither the agent nor `k8s-prepare` renders the usual static
pods. If the agent dies in the middle, the next one finds the file, stops that etcd and renders all
static pods without the flag. If the node reboots, `/run` is empty and `k8s-prepare` renders the
static pods. Nothing on VAR says that a recovery ran, so none resumes on its own, and the operator
runs the command again. While a recovery runs, the agent holds the lock on the control plane's
files, so neither a renewal nor a preparation renders the static pods.

The agent stops the pods itself because the kubelet may not. After its start, a kubelet neither
stops nor replaces a static pod until it has read its pods from the API server once. If the node
rebooted after the others were lost, that never happens, because without a quorum no API server is
ready. So the agent removes the manifests and restarts the kubelet, which then does not know the
pods and leaves them alone. The agent stops them through containerd's socket and waits until etcd no
longer listens. The node's other pods keep running.

If another member answers in step 2, the agent renders the usual static pods again, and the hook
answers `MEMBER_ANSWERS`. If anything else in step 2, step 3 or the stop in step 4 fails, the agent
stops the control plane again, renders the usual static pods, and the hook answers `DENIED` with the
reason `RECOVERY_FAILED`. If an etcd that got the flag cannot be stopped, the control plane stays
stopped, the node stays busy and the agent keeps trying. The hook does not answer `RETRY`, because
chalkctl would then start the recovery over on its own. etcd removes the other members as soon as it
starts with the flag, so after a failure in step 3 or 4 the message warns that they may be gone
already.

The cluster ID stays, so the one in chalkctl's secrets file stays valid and the lost control planes
can be reinstalled and join. For the same reason, nothing can tell two clusters apart if the others
still ran when the node recovered. [Recover from the last control
plane](../k8s/ha-control-plane.md#recover-from-the-last-control-plane) says what to check before.

## Workers join with the certificate from their materials

A worker receives a kubelet client certificate for its own name in its materials. Its kubelet
registers at the cluster endpoint with that certificate, so the worker needs no token and no join
step of its own, and the descriptor counts it as joined once its Node is Ready.
[Kubernetes certificates](certificates.md#kubelets-renew-their-own-certificates) explains how the
kubelet renews it and gets its serving certificate.

## One healthy control plane holds the VIP

A VIP is an address of the API server that one healthy control plane holds at a time.
`k8s-vip.service` runs the election on every control plane of a cluster with a VIP. When a control
plane's own etcd member is unhealthy, its API server fails its readiness and the VIP moves to
another control plane.
[One healthy control plane holds the VIP](networking.md#one-healthy-control-plane-holds-the-vip)
describes the election.

## The agent applies the add-ons and the Addon documents

After the API server is ready, the agent applies a list of objects with server-side apply, as
field manager `chalkd`, forcing conflicts, so it takes over fields that other managers changed.
It renders the first objects from the node's cluster, in this order:

1. RBAC: `cluster-admin` for the group `chalkos:cluster-admins` of admin kubeconfigs, the
   self-renewal of kubelet client certificates for the group `system:nodes`, and kubelet access
   for the API server;
2. kube-proxy, unless the image's `chalkos.k8s.kubeProxy.enable` is `false`;
3. the pod network, flannel, unless the image's `chalkos.k8s.cni.provider` is `none`;
4. CoreDNS.

The objects of the node's `Addon` documents come last, in the order of the documents' names. An
`Addon` document holds any Kubernetes objects, such as a namespace for the cluster's applications:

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

The agent applies the list each time the control plane's loop starts on a bootstrapped control
plane:

- at boot;
- after the node's cluster changed, which restarts the agent;
- after its materials changed, which restarts it too;
- when a delivery changes the node's `Addon` documents, which reloads the agent and restarts no
  unit.

An image upgrade or a changed config therefore rolls out changed add-ons without a separate step.
An object that fails to apply is retried every 10 seconds. An object that an `Addon` document no
longer holds is not deleted.

From the moment the API server is ready, the agent also runs, about every 10 seconds, the approver
of kubelet serving certificates, the label of its own Node, and the admission policy of retired
names, beside the apply. An object that fails to apply therefore does not leave kubelets without
serving certificates.

## Addon documents reach the agent alone

The objects of an `Addon` may include Secrets, so the flavor declares `Addon` a
[withheld kind](https://chalkos.dev/how-it-works/node/config/#withheld-kinds-stay-out-of-run).
chalkd never writes its documents below `/run/chalkos/config` for the node's services. It hands
them only to `k8s-agent.service`, the one unit granted the kind, as its credentials. Every view of
the config, such as `chalkctl config apply --diff`, shows the values of those Secrets as hashes.

Only bootstrapped control planes apply the objects. A worker given an `Addon` document holds it,
and its agent applies nothing.

## The status names the Kubernetes state

The state in the first line of the node's section of `chalkctl status` names what the node waits
for, or why it stopped. The diagram shows how a node moves between the states.

```mermaid
stateDiagram-v2
    state "no materials" as NoMaterials
    state "preparing" as Preparing
    state "preparation failed" as Failed
    state "waiting for the cluster" as Waiting
    state "joining the cluster" as Joining
    state "bootstrapped" as Bootstrapped
    state "joined" as Joined
    state "left etcd" as Left
    state "etcd data missing" as Missing
    [*] --> NoMaterials
    NoMaterials --> Preparing: materials delivered
    Preparing --> Failed: a step fails
    Preparing --> Joined: worker
    Preparing --> Waiting: control plane
    Waiting --> Bootstrapped: bootstrap hook
    Waiting --> Joining: finds the cluster
    Joining --> Bootstrapped: promoted to voter
    Bootstrapped --> Left: chalkctl k8s etcd-leave
    Bootstrapped --> Missing: /var/lib/etcd emptied
```

A control plane that joined reports `bootstrapped` like the first one, since both render their
static pods at boot from then on. A bootstrapped control plane adds `recovering etcd: <step>` while
it recovers etcd. It and a joined worker can also add a problem to their state, such as an etcd
member that belongs to another cluster than the other control planes' members, or a worker's Node
without a pod range of one of the cluster's families:

```text
kubernetes: worker, joined: the Node has no ipv6 pod range; the control plane allocates ranges of the families the cluster was created with
```

[Kinds](../reference/kinds.md) lists every state, and
[Troubleshoot Kubernetes](../k8s/troubleshooting.md) acts on them.

## Limits

- An object removed from an `Addon` document is not deleted from the cluster. kubectl deletes it.
- chalkos-k8s has no etcd backup or restore command. etcd's data lives only on the control planes'
  VAR partitions. `etcd-recover` needs the data of one of them.
- The API server on a control plane uses only its own etcd member. When that member is unhealthy,
  that node's API server fails its readiness and the VIP moves to another control plane.
- A cluster of one or two control planes loses etcd's quorum, and with it the API server, while a
  control plane reboots. A cluster needs three control planes to stay up; one is enough for a lab.
- chalkos-k8s never removes a stale etcd member on its own.

## Related pages

- [How Kubernetes runs on a node](overview.md): the units, the agent, the materials and the config.
- [Bring up a cluster](../k8s/bootstrap.md) for the bring-up, and
  [Run a highly available control plane](../k8s/ha-control-plane.md) for joins and membership
  changes.
- [Operations](../reference/operations.md) for `chalkctl k8s etcd-members`, `etcd-leave`,
  `etcd-remove-member` and `etcd-recover`.
- [Kinds](../reference/kinds.md) for the flags, the add-ons and the status states.
