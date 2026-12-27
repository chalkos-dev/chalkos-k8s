---
title: "chalkctl k8s operations"
description: "Every operation of the k8s flavor that chalkctl k8s runs: the admin kubeconfig, etcd's members, etcd's restart reservation and the cluster registry, with their flags, credentials and output"
---

# chalkctl k8s operations

The k8s flavor declares ten operations in its images' orchestration descriptor, and chalkctl runs
them as subcommands of `chalkctl k8s`. `chalkctl kubernetes` is an alias, and
`chalkctl run k8s <operation>` runs the same operation in a form that never takes the flavor for
one of chalkctl's own commands:

```sh
chalkctl k8s <operation> [flags]
```

chalkctl reads the operations from the descriptor of the images the cluster files name, so the
commands exist with cluster files whose images carry the k8s flavor, or with `--address` naming
a node that runs such an image. `modules/k8s/operations.nix` and `modules/k8s/registry.nix`
declare them.

| Operation | What it does | Runs on | Needs |
| --- | --- | --- | --- |
| [`kubeconfig`](#kubeconfig) | Writes an admin kubeconfig of the cluster | chalkctl alone | the secrets file |
| [`etcd-members`](#etcd-members) | Lists the members of the cluster's etcd | the first control plane by name that answers | a reader client file or the secrets file |
| [`etcd-leave`](#etcd-leave) | Takes a control plane out of the cluster's etcd | the control plane `--node` names | an admin client file or the secrets file |
| [`etcd-remove-member`](#etcd-remove-member) | Removes a member from etcd through another control plane | the first other control plane by name that answers | an admin client file or the secrets file |
| [`etcd-recover`](#etcd-recover) | Makes a control plane etcd's only member after all others were lost | the control plane `--node` names | an admin client file or the secrets file |
| [`etcd-restart-lock`](#etcd-restart-lock) | Shows which control plane holds etcd's restart reservation | the first control plane by name that answers | a reader client file or the secrets file |
| [`etcd-restart-unlock`](#etcd-restart-unlock) | Deletes etcd's restart reservation of the holder it names | the first control plane by name that answers | an admin client file or the secrets file |
| [`registry-list`](#registry-list) | Lists the images of the cluster registry | every node | a reader client file or the secrets file |
| [`registry-delete`](#registry-delete) | Deletes an image from the cluster registry | every node | an admin client file or the secrets file |
| [`registry-gc`](#registry-gc) | Frees the space of blobs no image references | every node | an admin client file or the secrets file |

The three registry operations exist in images built with `chalkos.k8s.registry.enable`, which is
on by default. A node that serves the cluster registry answers them with `RETRY` while its registry
is stopped, so none of them passes over it.
[If something goes wrong](../k8s/cluster-registry.md#if-something-goes-wrong) says what to do then.

## Flags of every operation

Every operation takes these flags besides its own:

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--address` | list of [NODE=]ADDR | each node's address in the cluster files | Address of a node's chalkd: ADDR for the one node the command reaches, or NODE=ADDR for any node, where ADDR is host or host:port; may be repeated. |
| `--client` | string | the context's credentials, unless --secrets is given | Client file to authenticate with instead of the secrets file. |
| `--cluster`, `-c` | string | the context's cluster unless --file is given, else the only one | Cluster to operate, of those the cluster files name. |
| `--context` | string | $CHALKOSCONTEXT, else ./chalkos.yaml when it exists and is not the current context's, else the current context | Context to run the command with, of those chalkctl context list shows. |
| `--file`, `-f` | string | the context's file, else chalkos.yaml in the current directory, when it exists | Cluster file, or a folder whose *.yaml and *.yml files are read in name order, without its subfolders. |
| `--identity` | list of string | the identities [SOPS finds](https://chalkos.dev/operate/secrets/) | File holding an age identity to decrypt the secrets with; may be repeated. |
| `--overwrite` | boolean | `false` | Replace the files of the operation's outputs. |
| `--runs-dir` | string | $CHALKOSRUNSDIR, else runs/ beside the secrets file, else $XDG_STATE_HOME/chalkos/runs | Directory of the cluster's run lock, run record and outputs record. |
| `--secrets` | string | the context's secrets, else the spec.secrets.file.path of the command's Cluster | Secrets file path (.age, .enc.*, or plaintext), provider URI, or - for standard input. |
| `--timeout` | duration | `10m0s` | How long the whole operation may run; a step whose hook answers RETRY is asked again until then. |

Each operation also takes a flag per output, named after the output, that writes the output to a
file; `-` is standard output. A flag that is not given takes its default from the descriptor of the
cluster's images. An operation whose hooks change the cluster, such as `etcd-leave`, takes the
cluster's run lock first.

chalkctl prints a line per step as it runs, with the hook, the node it ran on, the hook's answer
and its message, and then the output. The examples on this page come from the e2e test
TestKubernetesCluster, whose commands also name its cluster files and secrets file; file paths
are shortened.

## kubeconfig

```sh
chalkctl k8s kubeconfig [--user NAME] [--validity DURATION] [--kubeconfig FILE] [flags]
```

Writes a kubeconfig whose client certificate chalkctl issues from the cluster's Kubernetes CA in
the secrets file. The certificate names `--user` as its common name and the group
`chalkos:cluster-admins` as its organization. The control planes bind that group to the
`cluster-admin` ClusterRole, a binding RBAC can remove, unlike the built-in `system:masters`.

The kubeconfig's server is the URL of the `Endpoint` that `spec.endpoint` of the `Cluster`
document names. It trusts every certificate the nodes accept for the Kubernetes CA. Its cluster is
named after the cluster, its user after `--user`, and its context is `<user>@<cluster>`.

No node takes part. chalkctl refuses the operation when the flavor's descriptor came from a node
`--address` names, because a node never decides what chalkctl issues from the cluster's CAs; name
the image in cluster files instead.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--user` | string | `admin` | The user the client certificate names. |
| `--validity` | duration | `8h` | How long the client certificate is valid. |
| `--kubeconfig` | string | `kubeconfig` | File to write the kubeconfig to, - for standard output. It is written with mode 0600, and replaces an existing file only with `--overwrite`. |

```console
$ chalkctl k8s kubeconfig --cluster lab --user e2e --validity 1h --kubeconfig kubeconfig
issue   credential from lab/ca, CN=e2e O=chalkos:cluster-admins, 1h OK  sha256:3cb375f381ff… (credential, redacted)
render  kubeconfig                                          OK
wrote kubeconfig (mode 0600)
recorded in runs/lab.outputs.json: derives from ca, issued by sha256:c07a9f1342be
```

The operation declares that its output derives from the Kubernetes CA, the material `ca`. When it
writes the kubeconfig to a file, chalkctl records the run in `runs/<cluster>.outputs.json`, and a
rotation of the Kubernetes CAs waits until the kubeconfig is written again, as
[Keep kubeconfigs current through a rotation](../k8s/kubeconfig.md#keep-kubeconfigs-current-through-a-rotation)
describes. A kubeconfig written to standard output is not recorded.

A kubeconfig grants `cluster-admin` until its certificate expires or a rotation of the Kubernetes
CAs finishes. Write a new one when it expires.

## etcd-members

```sh
chalkctl k8s etcd-members [--members FILE] [flags]
```

Lists the members of the cluster's etcd as the first control plane by name that answers sees them:
each member's name, its ID in hex, whether it is a voter or still a learner, whether it leads,
whether it is healthy, and why an unhealthy one is.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--members` | string | standard output | File to write the table to, - for standard output. |

```console
$ chalkctl k8s etcd-members --cluster lab
etcd-members etcd-members on cp1                                 OK  members: 1
NAME  ID                VOTER  LEADER  HEALTHY  PROBLEM
cp1   2ba6e48b8cf1a0c1  true   true    true
```

## etcd-leave

```sh
chalkctl k8s etcd-leave --node NODE [--through-others] [--leader MEMBER] [--left FILE] [flags]
```

Takes the control plane `--node` names out of the cluster's etcd. The node releases the VIP, has
the other voters remove its member, stops its control plane and etcd, deletes its etcd data and
records that it left. It does not join the cluster again, also after a reboot; reinstall it to
bring it back. A node that etcd removed already, as through `etcd-remove-member`, finishes the
leave locally.

The node itself runs the leave, so it must answer. The leave is refused when the voters left would
have fewer healthy members than their quorum, the majority of voters etcd needs to accept a write,
and it fails on the cluster's last voter, which no other voter can remove.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--node` | string | — | The control plane that leaves. |
| `--through-others` | boolean | `false` | Remove its member through the other members although it does not answer itself, as when the node lost its pinned address. |
| `--leader` | string | — | The member to hand etcd's leadership to when the one removed leads; empty lets etcd choose. |
| `--left` | string | standard output | File to write the result to, - for standard output. |

The node answers `<node> left etcd; reinstall it to join the cluster again`. A refusal names its
cause:

| Refusal | Cause |
| --- | --- |
| `without <node> etcd has <n> voters, <h> healthy, fewer than the <q> a quorum needs` | Another voter is unhealthy. Bring it back first; `etcd-members` shows which one. |
| `this node's etcd member <node> does not answer at <url>; pass --through-others to remove it through the other members, as when the node lost its pinned address` | The node's own member does not answer. |
| `the node left etcd already; reinstall it to join the cluster again` | The node left before. |
| `the node is not an etcd member` | The node never joined. |

[`chalkctl node remove`](https://chalkos.dev/reference/cli/chalkctl_node_remove/) runs the same
leave on a control plane, without `--through-others`, before it retires the node's name.

## etcd-remove-member

```sh
chalkctl k8s etcd-remove-member --member MEMBER [--ignore-quorum] [--leader MEMBER] [--removed FILE] [flags]
```

Removes a member from the cluster's etcd through another control plane, for a control plane whose
machine is gone or that was reinstalled without leaving. `--member` takes the member's name or its
ID in hex, as `etcd-members` lists them. The operation runs on the first control plane by name
other than the member. It refuses that node's own member, which `etcd-leave` takes out.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--member` | string | — | The member to remove, by name or ID. |
| `--ignore-quorum` | boolean | `false` | Remove it although the voters left would not keep a healthy quorum. |
| `--leader` | string | — | The member to hand etcd's leadership to when the one removed leads; empty lets etcd choose. |
| `--removed` | string | standard output | File to write the result to, - for standard output. |

The control plane answers `removed the etcd member <name> (<id>)`. A removal that would leave fewer
healthy voters than the quorum is refused with the message of a leave's refusal, followed by
`pass --ignore-quorum to remove it anyway`. After a removal with `--ignore-quorum`, etcd accepts no
writes until enough of the remaining members are healthy again. An etcd that has already lost its
quorum cannot remove a member, with or without the flag; [`etcd-recover`](#etcd-recover) is for
that.

## etcd-recover

```sh
chalkctl k8s etcd-recover --node NODE --lost MEMBER[,MEMBER...] [--recovered FILE] [flags]
```

Makes the control plane `--node` names etcd's only member, after all others were lost for good and
etcd has no quorum. The node keeps its etcd data, its member ID and the cluster ID. Power the lost
machines off for good first: [Recover from the last control
plane](../k8s/ha-control-plane.md#recover-from-the-last-control-plane) says why, what is lost, and
how the others join again.

`--lost` has to name every other member, by name or by ID in hex, and no other. If two members have
the same name, give their IDs. The list confirms that none of them comes back. If etcd has no quorum
and none of the others answers, a command without `--lost` is refused with the list to give.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--node` | string | — | The control plane that keeps its etcd data and becomes etcd's only member. |
| `--lost` | list of string | — | All other members of etcd, by name or ID, comma-separated or repeated. Their machines have to be powered off for good. |
| `--recovered` | string | standard output | File to write the result to, - for standard output. |

The recovery stops the node's control plane twice, so its API server is down until the end. It runs
in the node's agent. Until it ends, the hook answers `RETRY` with
`the node is recovering etcd: <step>` about once a minute, and chalkctl asks again. If chalkctl
stops first, as at its `--timeout`, the recovery goes on, and the same command waits for it again. A
delivery to the node waits too. With another `--lost`, a second command is refused while the first
recovery runs.

The node answers
`etcd <id> runs on <node> alone; removed <members>; reinstall their machines before they join again, and never start their old disks`.
A refusal changes nothing on the node, apart from `RECOVERY_FAILED` and a `MEMBER_ANSWERS` that
comes after the control plane was stopped. After these two, the agent writes the usual static pods
again, unless the message says that the control plane is stopped. The reasons:

| Reason | Cause | What to do |
| --- | --- | --- |
| `LEFT_ETCD`, `NOT_ETCD_MEMBER` | The node left etcd, never joined it, was removed from it, or lost its etcd data. | Recover etcd on another control plane. |
| `REFUSED` | `extraArgs.etcd` of the `Cluster` document sets `force-new-cluster`. With it, every restart of etcd would remove the members that joined later. | Remove the flag from the node's config first. |
| `LEARNER` | The node's member is a learner, which may lack data. | Recover etcd on another control plane. |
| `OWN_MEMBER` | etcd already runs with this node as its only member. | Nothing to recover. After a recovery that was interrupted or failed, this says that it took effect. |
| `QUORUM` | etcd still answers a request that needs a quorum, or the node's member knows a leader. | Remove a lost member with [`etcd-remove-member`](#etcd-remove-member). |
| `MEMBER_ANSWERS` | Another member accepts a connection at one of its etcd addresses, or an API server is ready at the cluster's endpoint. | Power the machine the message names off for good, or bring it back into the cluster. If an API server is ready at the endpoint, the cluster still runs elsewhere, so do not recover. |
| `LOST_MEMBERS` | `--lost` does not name exactly the other members, or a recovery with another `--lost` runs. | Check that each member the message names is gone, then pass the list it gives. |
| `RECOVERY_FAILED` | The recovery started and did not finish. The message says why. | Keep the lost machines off and run the command again, as chalkctl does not repeat it on its own. If the message says that etcd may already have removed the others, never start their old disks again. If it begins with `etcd has this node as its only member now`, the recovery took effect and only the start of the control plane or etcd is still open. If it says that the node's control plane is stopped until the agent has stopped etcd, the agent keeps trying, and deliveries wait meanwhile. If it says that the static pods could not be written, or the agent does not get further, fix the cause and power-cycle the machine first. `chalkctl node reboot` refuses, because the cluster is not healthy. |

The checks run in this order, so a wrong `--lost` shows only once no other member answers. If the
node's own etcd does not answer, the hook answers `RETRY` with `this node's etcd does not answer`.
Without a quorum the kubelet restarts etcd now and then, so a later try gets through. [The control
plane](../how-it-works/control-plane.md#etcd-starts-alone-once-to-recover-from-the-last-member)
describes the steps.

## etcd-restart-lock

```sh
chalkctl k8s etcd-restart-lock [--lock FILE] [flags]
```

Shows etcd's restart reservation, which a control plane takes before a planned restart of its
etcd member: a renewal of its certificates, until the member is a healthy voter and serves the
renewed certificate, or for five minutes at most, a rollout's reboot, until the member is a
healthy voter again, or a delivery that may restart etcd, until the run has kept the config. The
last two end after 30 minutes at the latest, when their lease expires.
[Upgrades](../how-it-works/upgrades.md#one-etcd-member-restarts-at-a-time) explains it. The answer
names the holder, when its lease was granted, how long the reservation lasts at most, and the
lease's ID and length. A holder that takes the reservation again moves it to a new lease, so the time is
that of its latest reservation.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--lock` | string | standard output | File to write the result to, - for standard output. |

```console
$ chalkctl k8s etcd-restart-lock --cluster lab
etcd-restart-lock etcd-restart-lock on cp1                       OK  cp2 holds etcd's restart reservation since 2026-12-11T09:14:05Z, for 27m13s more at most (lease 694d7b2c1e0a5f13 of 30m0s)
```

Without a holder the control plane answers `no one holds etcd's restart reservation`.

## etcd-restart-unlock

```sh
chalkctl k8s etcd-restart-unlock --holder NODE [--lease ID] [--unlocked FILE] [flags]
```

Deletes etcd's restart reservation while the holder `--holder` names holds it, on the lease
`--lease` names when given, as [`etcd-restart-lock`](#etcd-restart-lock) shows them. The holder
need not answer, so the operation also frees a reservation whose node is gone. Use it when a node
that holds the reservation will not come back, so renewals and reboots of the other control planes
need not wait for the lease to expire. Delete it only when the holder's etcd member is not about to
restart: otherwise a second member may restart while the first is down, and with three voters
etcd then loses its quorum.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--holder` | string | — | The holder whose reservation to delete, as etcd-restart-lock shows it. |
| `--lease` | string | — | The ID of the reservation's lease, as etcd-restart-lock shows it; any lease when empty. |
| `--unlocked` | string | standard output | File to write the result to, - for standard output. |

```console
$ chalkctl k8s etcd-restart-unlock --cluster lab --holder cp2 --lease 694d7b2c1e0a5f13
etcd-restart-unlock etcd-restart-unlock on cp1                   OK  deleted etcd's restart reservation of cp2
```

When another holder or lease holds the reservation, as when the one you looked at expired and
another control plane reserved since, the control plane answers DENIED `OTHER_HOLDER`, names the
holder, and deletes nothing. With `--lease` it also answers `OTHER_HOLDER` if the reservation is for a
reboot or a delivery and the holder is also renewing its certificates, for five minutes at most,
because its etcd member may still restart. Without a holder it answers `no one holds etcd's restart reservation`.

## registry-list

```sh
chalkctl k8s registry-list [--images FILE] [flags]
```

Lists the images of the [cluster registry](../k8s/cluster-registry.md) on every node that serves
it: each image's node, repository, tag and digest. Every node answers, and one that serves no
cluster registry says so.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--images` | string | standard output | File to write the list to, - for standard output. |

```console
$ chalkctl k8s registry-list --cluster lab
registry-catalog registry-catalog on cp1                             OK  images: 1
registry-catalog registry-catalog on w1                              OK  serves no cluster registry
render  images                                              OK
NODE             REPOSITORY                                       TAG                  DIGEST
cp1              cluster-registry.chalkos.test/e2e/busybox        1.37.0               sha256:66a6306db78bf2dbf3487f293aa8d6990d8e506fdffab9cc43fe422becf886e4
```

The diagnostic `chalkctl node diag <node> k8s-registry` lists the repositories of one node's
registry.

## registry-delete

```sh
chalkctl k8s registry-delete --image IMAGE [--deleted FILE] [flags]
```

Deletes an image, with every tag of its manifest, from the cluster registry on every node that
serves it. The image's blobs stay on disk until `registry-gc` frees them.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--image` | string | — | The image, `<repository>:<tag>` or `<repository>@<digest>`, its repository below the registry's root, such as docker.io/library/busybox:1.37.0. |
| `--deleted` | string | standard output | File to write the result to, - for standard output. |

```console
$ chalkctl k8s registry-delete --cluster lab --image cluster-registry.chalkos.test/e2e/busybox:1.37.0
registry-delete registry-delete on cp1                              OK  deleted cluster-registry.chalkos.test/e2e/busybox@sha256:66a6306db78bf2dbf3487f293aa8d6990d8e506fdffab9cc43fe422becf886e4 and its tags
registry-delete registry-delete on w1                               OK  serves no cluster registry
cp1: deleted cluster-registry.chalkos.test/e2e/busybox@sha256:66a6306db78bf2dbf3487f293aa8d6990d8e506fdffab9cc43fe422becf886e4 and its tags
w1: serves no cluster registry
```

## registry-gc

```sh
chalkctl k8s registry-gc [--freed FILE] [flags]
```

Frees the space of the blobs that no image of the cluster registry references, on every node that
serves it, and reports the bytes freed.

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--freed` | string | standard output | File to write the result to, - for standard output. |

```console
$ chalkctl k8s registry-gc --cluster lab
registry-gc registry-gc on cp1                                  OK  freed 2212725 bytes
registry-gc registry-gc on w1                                   OK  serves no cluster registry
cp1: freed 2212725 bytes
w1: serves no cluster registry
```

## See also

- [chalkctl run](https://chalkos.dev/reference/cli/chalkctl_run/) runs the operations of any
  flavor.
- [Run a highly available control plane](../k8s/ha-control-plane.md) uses the etcd operations.
- [The cluster registry](../k8s/cluster-registry.md) pushes the images these operations list and
  delete.
