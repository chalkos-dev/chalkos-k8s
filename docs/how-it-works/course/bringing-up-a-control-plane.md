---
title: "Bringing up a control plane"
description: "Chapter 3 of Part 2 of the course: how chalkctl config apply brings a cluster up, with one bootstrap, control planes that join etcd on their own, and workers that need no step"
---

# Bringing up a control plane

Chapter 3 of [Part 2 of the course](../index.md#the-course). It takes about 45 minutes: 15 for
this page and 30 for its readings. The homework is optional.

## The problem

Four machines are installed, and none of them runs Kubernetes. One of them has to create the
cluster's etcd, and that must happen exactly once. Two machines that each initialise etcd make two
clusters behind one endpoint, and each of them takes a part of the cluster's writes.

kubeadm leaves the choice to the operator, who runs `init` on one machine and `join` with a token
on the others. Nobody can log in to a chalkos node, and the command that replaces the login may run
twice, or lose its connection halfway. Who decides which node is first? What remembers that the
cluster exists? And how does a later node find out that it is not the first?

## The picture

A cluster comes up through `chalkctl config apply --cluster <name>`, and there is no bootstrap
command. chalkctl decides and remembers. The agent on each node, `k8s-agent.service`, acts and
refuses. Five ideas carry the mechanism:

- chalkctl decides who is first, and the secrets file remembers it. The `bootstrap` part of the
  flavor's descriptor selects the control planes, and chalkctl takes the first by name. It records
  the ID of the new etcd cluster in the secrets file, and never bootstraps a recorded cluster
  again.
- An agent creates a cluster only when the hook `bootstrap` asks for it. Without the hook, a
  control plane waits. With the hook, the agent still refuses when an API server answers at the
  cluster's endpoint.
- A marker in `/var/lib/k8s` commits the node before it acts. The agent writes `bootstrapped`
  before the static pods, and `joining` before it adds the node to etcd. A step that fails halfway
  is repeated, and never turns into a second cluster.
- Every further control plane joins on its own. Its materials are the whole request. Its agent
  finds the cluster at the endpoint, adds its etcd as a learner, and renders the API server only
  after etcd counts the node as a voter.
- A worker needs no step. Its materials hold a kubelet client certificate for its name.

<figure class="course-figure" id="fig-bringup">
--8<-- "docs/how-it-works/course/figures/bringup-cluster.svg"
<figcaption>Three control planes and a worker, installed and not brought up. An arrow from the workstation is a delivery of materials. The steps below bring the cluster up.</figcaption>
</figure>

Step through the bring-up. Before each step, ask what a second `chalkctl config apply` would do
if the first one died there.

<div class="course-steps" data-figure="fig-bringup" markdown>

1. The four machines run chalkd. `chalkctl install` delivers no materials, so no kubelet runs and
   every node reports `no materials`. The secrets file does not record the cluster `lab` as
   initialised.
   { data-lit="secrets cp1-agent cp2-agent cp3-agent w1-agent" }
2. `chalkctl config apply --cluster lab` finds no record and starts the bring-up. It takes the
   first control plane by name, cp1, and delivers its materials: the cluster's CAs and keys.
   { data-set="f-cp1=active" data-text="ctl='bootstrap lab on cp1'" }
3. `k8s-prepare.service` writes the certificates and the kubelet's files, and the kubelet starts,
   as [chapter 2](from-seven-kinds-to-a-running-kubelet.md) shows. The agent finds no marker and no
   cluster at the endpoint. It creates nothing and waits.
   { data-set="cp1-kubelet=written" data-text="cp1-state='waiting for the cluster' cp1-node='no API server'" }
4. chalkctl calls the hook `bootstrap` on cp1, and the hook asks the agent. No API server answers
   at the endpoint, so the agent pins the node's addresses and writes the marker `bootstrapped`.
   Only then does it render the four static pods into `/run/k8s/manifests`.
   { data-lit="chalkctl" data-set="cp1-etcd=written cp1-pods=written" data-text="cp1-state=bootstrapped cp1-marker='marker: bootstrapped' cp1-etcd='one member'" }
5. The kubelet starts the pods. etcd initialises a cluster of one member, the API server starts and
   the kubelet registers its Node. The agent applies the add-ons and the objects of the `Addon`
   documents. The hook answers `RETRY` until the Node is Ready, which takes until flannel runs.
   { data-lit="cp1-agent" data-set="cp1-etcd=active cp1-pods=active cp1-kubelet=trial addons=active" data-text="cp1-etcd='voter, leader' cp1-node='Node not Ready' addons='RBAC, kube-proxy, flannel, CoreDNS, then the Addon documents by name'" }
6. The Node is Ready and the control-plane pods are current. The hook answers `OK` with the etcd
   cluster's ID, and chalkctl records the ID in the secrets file. From here on, no command
   bootstraps `lab` again.
   { data-lit="chalkctl" data-set="cp1-kubelet=active secrets=trusted" data-text="cp1-node='Node Ready' ctl='records the ID' sec='lab: initialised' sec-id='ID 8f3a1c62…'" }
7. The joins begin with the control planes, one at a time. chalkctl delivers cp2's materials and
   only watches. cp2's agent finds the cluster at the endpoint and asks its API server for the etcd
   members. It writes the marker `joining`, pins its addresses and adds its etcd as a learner.
   { data-set="f-cp2=active cp2-kubelet=trial cp2-etcd=trial f-e12=trial" data-text="ctl='join cp2' cp2-state='joining the cluster' cp2-marker='marker: joining' cp2-etcd=learner cp2-node='Node not Ready'" }
8. cp2's etcd receives the data without a vote. Once it caught up, the agent promotes it to a
   voter, renders the other three static pods and replaces the marker by `bootstrapped`. chalkctl
   prints `join cp2: joined` when the node is a voter with a Ready Node and current pods.
   { data-set="cp2-etcd=active f-e12=active cp2-pods=active cp2-kubelet=active" data-text="cp2-etcd=voter cp2-state=bootstrapped cp2-marker='marker: bootstrapped' cp2-node='Node Ready'" }
9. Only now does cp3 get its materials, because etcd takes one learner at a time. It joins the
   same way. Three voters keep their quorum when one of them fails.
   { data-set="f-cp3=active cp3-etcd=active f-e23=active cp3-pods=active cp3-kubelet=active" data-text="ctl='join cp3' cp3-state=bootstrapped cp3-marker='marker: bootstrapped' cp3-etcd=voter cp3-node='Node Ready'" }
10. The workers come last, five at a time. w1's kubelet registers with the client certificate from
    its materials. Its agent reports `joined` as soon as the node is prepared, and chalkctl
    counts the node as joined when its Node is Ready.
    { data-set="f-w1=active w1-kubelet=active" data-text="ctl='join w1' w1-state=joined w1-node='Node Ready'" }
11. The bring-up is done, and the command goes on as on any other day: it reads the cluster's
    health, plans and delivers the config. A later `config apply` checks the recorded ID and joins
    only a node that holds no materials.
    { data-lit="chalkctl secrets" data-text="ctl='delivers the config'" }

</div>

Up to step 3 no cluster exists, and a second command starts over. From step 4 on, cp1's marker
answers a second hook call with `bootstrapped already` and the same cluster ID. From step 6 on,
chalkctl does not ask.

### The descriptor says it in two parts

The engine of chalkos knows nothing of etcd. The flavor's descriptor tells it whom to bootstrap,
where the cluster's ID comes from, in which order the others join and when a node counts as
joined:

```nix
--8<-- "modules/k8s/orchestration.nix:bring-up"
```

`role.coordinator` is a node whose `Node` document has the type `controlplane`. The `join` part
names no hook. The engine delivers materials, waits until `joined` holds for the node, and takes
the next one.

### Play the bring-up

`modules/k8s/sim/bring-up.yaml` simulates the bring-up of two control planes, cp-1 and cp-2, and a
worker, w-1, from nothing. The nodes are simulated: each answers the hooks with the facts that the
scenario gives it. The trail therefore shows the engine's half, which is what chalkctl does and in
which order. Play it line by line.

<div class="course-trail" markdown>

```text
--8<-- "modules/k8s/sim/bring-up.golden"
```

</div>

A `keys` line is the simulator's own. It names the materials that the node receives with their
private keys, as the roles of the descriptor cut them. A control plane gets all seven. A worker
gets none: its materials hold the certificates of two CAs and its own kubelet certificate.
`OK ""` is a simulated hook's answer. A real hook answers with the ID of the etcd cluster.

### A stale member stops a join

A control plane that is reinstalled without leaving etcd comes back with an empty disk, while etcd
still lists its member. The new agent could take that member over, and must not: only the operator
knows whether the machine that owned it is gone. The join therefore accepts a member as its own
only when the node remembers adding it, through its pinned addresses on VAR. Any other member with
the node's name or at its address is stale. The join stops and the status names the cure:

```text
joining the cluster at https://10.0.0.10:6443: etcd has a member cp2 already; remove it with chalkctl k8s etcd-remove-member --member cp2
```

### The status names the state

Every state in the steps is the first line of the node's section in `chalkctl status`. The agent
derives it from three things: whether materials are there, whether the preparation succeeded, and
which marker the node holds. A control plane without a marker reports
`waiting for the cluster at <endpoint>; bootstrap only the first control plane of a new cluster`,
which is true of the first node before its hook and of a later node before the first one serves.
A control plane that joined reports `bootstrapped`, like the first one.

## Read

About 30 minutes. The first six are sections of [The control plane](../control-plane.md).

1. [chalkctl config apply brings the cluster up](../control-plane.md#chalkctl-config-apply-brings-the-cluster-up),
   3 minutes. Look for the three parts of the bring-up and for the `RETRY` lines of a real one.
2. [The agent bootstraps the first control plane](../control-plane.md#the-agent-bootstraps-the-first-control-plane),
   4 minutes. Look for the five cases in which the agent refuses, and for what reads as no
   cluster.
3. [Further control planes join etcd on their own](../control-plane.md#further-control-planes-join-etcd-on-their-own),
   3 minutes. Look for how the node finds the etcd members and why a delivery waits for a join.
4. [A stale etcd member stops a join](../control-plane.md#a-stale-etcd-member-stops-a-join),
   4 minutes. Look for the difference between `etcd-remove-member` and `etcd-leave`.
5. [Workers join with the certificate from their materials](../control-plane.md#workers-join-with-the-certificate-from-their-materials),
   [The agent applies the add-ons and the Addon documents](../control-plane.md#the-agent-applies-the-add-ons-and-the-addon-documents)
   and
   [Addon documents reach the agent alone](../control-plane.md#addon-documents-reach-the-agent-alone),
   5 minutes. Look for when the agent applies the list again, and for what it never deletes.
6. [The status names the Kubernetes state](../control-plane.md#the-status-names-the-kubernetes-state),
   2 minutes. Follow a control plane and a worker through the diagram.
7. [Remove, revoke, bootstrap and join](https://chalkos.dev/reference/orchestration/#remove-revoke-bootstrap-and-join)
   in the reference of chalkos, 5 minutes. Read from "`bootstrap` and `join` describe". Look for
   what the engine does with a cluster that is recorded and reports another ID.
8. [Bring the cluster up](../../k8s/bootstrap.md#bring-the-cluster-up) and
   [Watch the nodes join](../../k8s/bootstrap.md#watch-the-nodes-join), 4 minutes. This is the
   operator's view of the steps above.

## In the code

| Part | File |
| --- | --- |
| The `bootstrap` and `join` parts, and the roles | `modules/k8s/orchestration.nix` |
| The hook `bootstrap` and the delivery check | `pkg/hooks/hooks.go` |
| The bootstrap and its refusals: `Bootstrap`, `bootstrap` | `pkg/agent/bootstrap.go` |
| The join: `superviseJoin`, `joinOnce`, `clusterAnswers` | `pkg/agent/join.go` |
| The choice of the join or the control plane's loop: `startLoops` | `pkg/agent/kubernetes.go` |
| The markers and the pin | `pkg/kubernetes/node/state.go`, `membership.go`, `addresses.go` |
| The static pods: `RenderStaticPods`, `RenderEtcd` | `pkg/kubernetes/node/staticpods.go` |
| etcd's members: `Own`, `AddLearner`, `Promote`, `OneCluster` | `pkg/kubernetes/etcd/etcd.go` |
| The control plane's loop and the apply: `applyOnce`, `objects` | `pkg/agent/controlplane.go` |
| The add-ons, `Addon` objects, server-side apply | `pkg/kubernetes/addons`, `translate`, `apply` |
| The states: `status` | `pkg/agent/status.go` |
| The agent's unit and the grant of the kind `Addon` | `modules/k8s/agent.nix` |
| The scenario and its trail | `modules/k8s/sim/bring-up.yaml`, `bring-up.golden` |

The second half of `joinOnce` is the join of steps 7 and 8. Read it for its order: each line makes
the next one safe to repeat.

```go
--8<-- "pkg/agent/join.go:join"
```

## Check yourself

??? question "The operator's laptop loses its connection in step 5, after etcd initialised and before chalkctl recorded the ID. What does the next `chalkctl config apply` do?"

    It bootstraps again, and nothing breaks. The secrets file has no record, so chalkctl takes
    cp1 again and calls the hook. The agent finds the marker
    `bootstrapped` and refuses to bootstrap, and the hook answers that as
    `OK "bootstrapped already: etcd cluster …"` with the ID of the cluster that exists. chalkctl
    records that ID. The record on the workstation and the marker on the node each cover the
    moment the other one misses.

??? question "cp2 holds its materials, and cp1 is switched off before cp2 found the cluster. Does cp2 create one?"

    No. An agent initialises etcd only inside the hook `bootstrap`, and the bring-up calls it
    on one node. cp2 finds no cluster at the endpoint and reports `waiting for the cluster at
    …; bootstrap only the first control plane of a new cluster`. It tries again every 10
    seconds and joins once cp1 serves.

??? question "cp2 loses power between adding its learner and the promotion. What does it do at the next boot, and what would it do without the marker `joining`?"

    It resumes. The marker and the pinned addresses are on VAR, so the agent finds its own
    member in etcd, starts etcd with it and goes on to the promotion. Its status reads
    `joining the cluster at <endpoint>: etcd member … catches up`. Without the marker, the
    node would look like a control plane that never started. Only the check for an API server
    at the endpoint would then keep a hook `bootstrap` from initialising a second etcd, and an
    endpoint that does not answer reads as no cluster. That is why the agent writes the marker
    before it adds the learner, and why a bootstrap refuses a node that started joining.

??? question "Why does cp2 render its API server only after the promotion, and not together with etcd?"

    The API server of cp2 uses cp2's own etcd member and no other. A learner is still catching
    up, and etcd lets it take no writes from clients. An API server on top of it could not
    serve. The agent therefore renders etcd alone, waits for the promotion, and only then
    renders the other three pods and marks the node `bootstrapped`. The marker comes last. A
    node that loses power before that resumes the join at the next boot.

??? question "The promotion of cp2 never completes. What happens to cp3 and to w1?"

    Neither gets materials. The control planes join in a wave of one at a time, and the workers
    are the wave after it. chalkctl waits 20 minutes for `joined` to hold for cp2 and then stops
    the bring-up. The agent of cp2 gives up a promotion after 10 minutes, says so in its status
    and tries again. The first homework shows the stop.

## Homework

Each exercise stands alone. They need a checkout of chalkos-k8s and no virtual machine. The first
one needs Nix, and the other two need Go.

### Observe: a control plane that stays a learner

About 15 minutes. chalksim runs a scenario against the descriptor and the hook table of the
flavor's image. Build it once from the root of the checkout, which takes a few minutes, and copy
the scenario:

```sh
mkdir -p /tmp/course/bring-up
nix build -o /tmp/course/chalksim .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalksim
cp modules/k8s/sim/bring-up.yaml modules/k8s/sim/bring-up.golden \
  modules/k8s/sim/controlplane.yaml modules/k8s/sim/worker.yaml /tmp/course/bring-up/
/tmp/course/chalksim/bin/chalksim run /tmp/course/bring-up
```

The run prints `PASS`. Now edit the facts of cp-2 in `/tmp/course/bring-up/bring-up.yaml`, so that
its etcd member stays a learner:

```yaml
etcd: {member: true, voter: false, learner: true, leader: false, clusterId: 8f3a1c62d0e94b17}
```

Predict the trail before you run the scenario again: its last line, and whether w-1 gets its
materials.

??? success "The bring-up stops at cp-2"

    ```text
    --- FAIL: TestChalksim (0.07s)
        --- FAIL: TestChalksim/bring-up (0.07s)
            chalksim_test.go:66: golden /tmp/course/bring-up/bring-up.golden differs (-golden +trail):
                ...
                   store     lab initialized, cluster ID 8f3a1c62d0e94b17
                   keys      cp-2: ca, encryptionKey, etcdCA, frontProxyCA, kubeletServingCA, nodeIssuer, serviceAccountKey
                   materials cp-2
                -join cp-2: joined
                -  keys      w-1: none
                -  materials w-1
                -join w-1: joined
                -bring-up done
                +bring-up stopped: cp-2 did not join within 20m0s: joined "node.status.k8s.nodeReady == \"True\" &&\n  (!role.coordinator || node.status.k8s.etcd.voter && node.status.k8s.controlPlanePodsCurrent)" does not hold (deadline_exceeded: context deadline exceeded)
                  to accept the new trail: go test -run 'TestChalksim/bring-up' -update
    FAIL
    ```

    cp-2 holds its materials and never becomes a voter, so `joined` never holds for it. The
    engine waits 20 minutes of virtual time and stops. w-1 is in the next wave and gets
    nothing. A real cluster in this state serves from cp-1 alone, while the agent of cp-2
    keeps trying. A later `chalkctl config apply` delivers materials only to the nodes that
    hold none, which is w-1 here.

To see the order of the waves as well, undo the edit, copy the entry of cp-2 as a third control
plane `cp-3` and rename w-1 to `a-1`. Then write the new trail and read it. The worker still
joins last, although its name sorts first:

```sh
/tmp/course/chalksim/bin/chalksim run --update /tmp/course/bring-up
cat /tmp/course/bring-up/bring-up.golden
```

??? success "The trail with three control planes"

    ```text
    bootstrap lab on cp-1
      keys      cp-1: ca, encryptionKey, etcdCA, frontProxyCA, kubeletServingCA, nodeIssuer, serviceAccountKey
      materials cp-1
      bootstrap on cp-1: OK ""
      store     lab initialized, cluster ID 8f3a1c62d0e94b17
      keys      cp-2: ca, encryptionKey, etcdCA, frontProxyCA, kubeletServingCA, nodeIssuer, serviceAccountKey
      materials cp-2
    join cp-2: joined
      keys      cp-3: ca, encryptionKey, etcdCA, frontProxyCA, kubeletServingCA, nodeIssuer, serviceAccountKey
      materials cp-3
    join cp-3: joined
      keys      a-1: none
      materials a-1
    join a-1: joined
    bring-up done
    ```

### Change: let a join take a member over

About 15 minutes. `Own` in `pkg/kubernetes/etcd/etcd.go` decides whether a member that etcd lists
is the joining node's own. Its condition starts with `!resume`: a node that does not remember
adding a member owns none. Remove that operand, so the line reads:

```go
if (m.Name != name && m.Name != "") || !atPeerURL {
```

Predict which cases of `TestOwn` fail. Then run the tests of the package, which start a real etcd
in the test process:

```sh
go test ./pkg/kubernetes/etcd -run 'TestOwn|TestJoinResumesOrFindsStaleMember'
```

??? success "A node without memory takes the member over"

    ```text
    --- FAIL: TestJoinResumesOrFindsStaleMember (0.21s)
        etcd_test.go:178: join without resume: <nil>, want the stale member
        etcd_test.go:192: reinstalled node: <nil>, want the stale member m2
    --- FAIL: TestOwn (0.00s)
        etcd_test.go:227: started member, no memory: Own() = cp2, true, <nil>
        etcd_test.go:227: added member, no memory: Own() = 2 (not started, https://10.0.0.12:2380), true, <nil>
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd	0.219s
    FAIL
    ```

    The two cases without memory now return the member as the node's own. The second line of
    the first test is the case that matters: a reinstalled node, with an empty disk, would
    start etcd as a member that the others know with data. Undo the change with
    `git checkout pkg/kubernetes/etcd/etcd.go`.

### Read: the refusals of a bootstrap

About 15 minutes. Read `bootstrap` in `pkg/agent/bootstrap.go` from its first line to the call of
`WritePin`. List each refusal and the state of the node that causes it. Then answer: which of
them does the hook turn into `OK`, and why only that one? Check the answer against the hook
`bootstrap` in `pkg/hooks/hooks.go` and against `TestBootstrapRefusedWhileClusterAnswers` in
`pkg/agent/join_test.go`:

```sh
go test ./pkg/agent -run 'TestBootstrapRefused|TestJoinStopsAtStaleMember'
```

??? success "Only a node that is a member already counts as done"

    ```text
    ok  	github.com/chalkos-dev/chalkos-k8s/pkg/agent	0.570s
    ```

    The agent refuses a node that is bootstrapped or joined, that left etcd, that holds etcd
    data, whose preparation is not done, that is joining or started to join, and a node at
    whose endpoint an API server answers, of the cluster's CA or of another one. Only the
    first refusal means that the cluster exists and this node serves it, so the agent's socket
    answers it with the cluster's ID and the hook answers `OK "bootstrapped already: …"`. Every
    other refusal reaches chalkctl as `RETRY` with the reason, until the hook's timeout of 10
    minutes.

## Next

[Chapter 4](certificates-and-kubeconfigs.md) opens the materials that every step above delivered:
the four CAs, the keys, and which node holds which. The VIP that the endpoint may be belongs to
[chapter 5](addresses-the-vip-and-pod-traffic.md), and the order of an upgrade to
[chapter 6](upgrades-behind-quorum.md).

To go deeper into this chapter:

- [The control plane](../control-plane.md), whole, with its limits.
- [Run a highly available control plane](../../k8s/ha-control-plane.md) for adding, removing and
  reinstalling a control plane.
- [Troubleshoot Kubernetes](../../k8s/troubleshooting.md) for what to do in each state.
