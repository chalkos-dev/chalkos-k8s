---
title: "Upgrades behind quorum"
description: "Chapter 6 of the course: how the flavor's descriptor orders an upgrade so that etcd keeps its quorum, the API server keeps to the version skew and each node is drained"
---

# Upgrades behind quorum

Chapter 6 of [the course](../index.md#the-course). It takes about 45 minutes: 15 for
this page and 30 for its readings. The homework is optional.

## The problem

[Upgrades, rollback and runs](https://chalkos.dev/how-it-works/course/upgrades-rollback-and-runs/),
a chapter of the chalkos course, ends with a run that takes a cluster's nodes to a new image, wave
by wave. The trial boot makes each node's step safe. The base knows nothing of what the nodes are to
each other, and in a Kubernetes cluster three things break when the wrong node goes down at the
wrong time:

- etcd answers only while a majority of its voters does, and the API server needs etcd.
- A kubelet must not be newer than its API server, and the API servers of a cluster must stay
  within one minor release of each other.
- A node's pods must move before the node goes down, within their PodDisruptionBudgets.

chalkctl cannot check any of this itself. The engine holds no rule of any flavor, and an
operator's client file carries no Kubernetes credentials. So the flavor says what must hold, in the
descriptor that
[Extension points and flavors](https://chalkos.dev/how-it-works/course/extension-points-and-flavors/)
introduced, and the nodes answer.

## The picture

- A release moves in two runs. The control plane moves through config, with
  `chalkctl config apply`. The kubelets move through images, with `chalkctl upgrade`, because each
  image carries one kubelet.
- Before a run changes any node, the flavor's plan hook holds the versions it gives the nodes to
  the version skew policy.
- The descriptor's `order` takes the control planes first and one at a time.
- Before a control plane goes down, a gate asks another one whether etcd keeps its quorum
  without it.
- One reservation in etcd keeps the planned restarts of its members apart, a run's reboots, its
  deliveries and the certificate renewals.
- A control plane's agent drains each node.

<figure class="course-figure" id="fig-upgrade-waves">
--8<-- "docs/how-it-works/course/figures/upgrade-waves.svg"
<figcaption>A cluster on Kubernetes 1.36.7. The steps below move it to 1.37.3.</figcaption>
</figure>

Step through both runs. Before each step, count the voters that still answer if the lit node goes
down now.

<div class="course-steps" data-figure="fig-upgrade-waves" markdown>

1. The operator names the images of 1.37.3 in the `Cluster` document and runs
   `chalkctl config apply`. The engine calls the hook `plan` on cp1. One minor up is within the
   skew policy, so the hook answers `the API server goes to 1.37.3` and two stages:
   `control-plane`, then `nodes`.
   { data-lit="run" data-set="run=written" data-text="run-cmd='config apply' run-plan='plan: two stages' run-stage='stage: control-plane'" }
2. The first wave is cp1 alone. The `beforeDelivery` gate `etcd-quorum` asks cp2 whether etcd
   keeps its quorum while cp1's API server restarts. Then cp1 gets the config on trial, and its
   kubelet replaces the static pods with ones of the new images.
   { data-lit="f-cp cp2 etcd" data-set="cp1=trial" data-text="run-wave='wave: cp1' cp1-api='API server 1.37.3' cp1-note='config on trial'" }
3. The `delivered` gate `components-current` passes once cp1's Node is Ready and its control-plane
   pods run the new images. chalkctl confirms the trial. cp2 and cp3 follow the same way, one wave
   each.
   { data-lit="f-cp" data-set="cp1=blessed cp2=blessed cp3=blessed" data-text="run-wave='waves: cp1, cp2, cp3' cp1-note='config confirmed' cp2-api='API server 1.37.3' cp2-note='config confirmed' cp3-api='API server 1.37.3' cp3-note='config confirmed'" }
4. The stage `nodes` requires that every bootstrapped control plane runs the new API server. It
   does, so the workers get the config. Their kubelets stay at 1.36.7, one minor behind, which
   the policy allows.
   { data-lit="f-w" data-set="w1=blessed w2=blessed" data-text="run-stage='stage: nodes' run-wave='waves: w1, w2' w1-note='config delivered' w2-note='config delivered'" }
5. The second run is `chalkctl upgrade` to the image `k8s-1-37`. No API server changes, so the
   plan hook answers `the API server stays` and no stages. It only checks that no new kubelet is
   ahead of the oldest API server. The descriptor's `order` makes the waves: each control plane
   alone, then the workers.
   { data-lit="run" data-set="cp1=inactive cp2=inactive cp3=inactive w1=inactive w2=inactive" data-text="run-cmd=upgrade run-plan='plan: no stages' run-stage='waves from order' run-wave='wave: cp1' cp1-note='waits for its wave' cp2-note='waits for its wave' cp3-note='waits for its wave' w1-note='waits for its wave' w2-note='waits for its wave'" }
6. cp1 stages the image, which changes nothing that runs. Then the `beforeReboot` gate
   `etcd-quorum` asks cp2. Two of the three voters are healthy without cp1, and a quorum of three
   needs two, so the gate passes.
   { data-lit="f-cp cp2 etcd" data-set="cp1=written" data-text="cp1-note='image staged, gate asked' etcd-quorum='without cp1: 2 healthy voters of 3'" }
7. The actions hold cp1. `etcd-restart-reserve` takes the reservation in cp1's name.
   `etcd-move-leader` hands etcd's leadership to cp2. `drain` cordons cp1 and evicts its pods.
   { data-lit="cp2" data-set="cp1=staged etcd=written" data-text="cp1-etcd='etcd: voter' cp2-etcd='etcd: voter, leads' cp1-note='cordoned, drained' etcd-lock='restart reservation: cp1 holds it, for 30 minutes at most' etcd-quorum='3 of 3 voters healthy; a quorum needs 2'" }
8. cp1 activates the image and reboots into it on trial. etcd runs on two voters, which is its
   quorum. The descriptor expects this degradation for 15 minutes, as long as cp1 is the only
   node that is unhealthy.
   { data-set="cp1=trial etcd=trial" data-text="cp1-kubelet='kubelet 1.37.3' cp1-etcd='etcd: member restarts' cp1-note='reboots on trial' etcd-quorum='2 of 3 voters healthy; a quorum needs 2'" }
9. The `ready` gate `node-ready` passes, and cp1's boot is found healthy. `uncordon` releases the
   node. `etcd-restart-release` answers `RETRY` until cp1's member is a healthy voter again, then
   deletes the reservation. The cluster's health must hold for a minute before the next wave.
   { data-set="cp1=blessed etcd=blessed" data-text="cp1-etcd='etcd: voter' cp1-note='healthy, uncordoned' etcd-quorum='3 of 3 voters healthy; a quorum needs 2' etcd-lock='restart reservation: free'" }
10. cp2 and cp3 take the same steps, one wave each. cp2 leads etcd by now, so it hands the
    leadership back to cp1, the first other healthy voter by name.
    { data-lit="f-cp etcd" data-set="cp2=blessed cp3=blessed" data-text="run-wave='waves: cp2, cp3' cp2-kubelet='kubelet 1.37.3' cp2-etcd='etcd: voter' cp2-note='healthy, uncordoned' cp3-kubelet='kubelet 1.37.3' cp3-note='healthy, uncordoned' cp1-etcd='etcd: voter, leads'" }
11. The workers follow, `--max-unavailable` at a time, which is one by default. A worker is no
    coordinator, so no step asks etcd for it. A control plane drains it before its reboot and
    uncordons it after.
    { data-lit="f-w cp1" data-set="w1=blessed w2=blessed" data-text="run-wave='waves: w1, w2' w1-kubelet='kubelet 1.37.3' w1-note='healthy, uncordoned' w2-kubelet='kubelet 1.37.3' w2-note='healthy, uncordoned'" }

</div>

At no step is a kubelet newer than an API server, and at no step are two etcd members down by
plan. When one upgrade carries the new config and the new images, the plan hook orders it the
same way. Its stage `control-plane` gives the control planes the config on the images they run,
and its stage `kubelets` then gives every node its image.

### The descriptor says it with roles, order and phases

The flavor writes its descriptor in Nix. Its three roles are expressions over a node:
`coordinator` is a node whose config has a `Node` document of type `controlplane`, `member` is a
node that has bootstrapped or joined, and `vipHolder` is the node that holds the VIP. `order` uses
the first:

```nix title="modules/k8s/orchestration.nix"
--8<-- "modules/k8s/orchestration.nix:order"
```

The first two entries take the coordinators one at a time: the first those that an earlier run left
cordoned, so that they take pods again before the next node is drained, the second the others. The
`when` of the second holds for a node whose image changes or whose API server changes. In a delivery
that changes neither, the second entry is skipped and its control planes go with the rest. The
phases around a reboot carry the rules:

```nix title="modules/k8s/orchestration.nix"
--8<-- "modules/k8s/orchestration.nix:reboot"
```

Each step names a hook, the node that answers and a `when` over the target's roles.
`anyControlPlane` selects any coordinator that is an etcd member, and `anyOtherControlPlane` any
except the target: a node that goes down is the wrong one to ask what remains. A worker fails
`role.coordinator`, so it skips the etcd steps and keeps `drain` and `uncordon`. `vip-release`
runs on the target itself, when it holds the VIP. It also keeps the target out of the VIP election
for ten minutes, which `vip-resume` ends when the reboot was called off. A holder with an older
image may lack that hook. Its facts then have no `vip.resume`, the run skips the step, and the ten
minutes pass.

A gate that answers `RETRY` is asked again until the phase's `timeout`, and then the run fails.
`voters` counts the cluster's etcd voters. With fewer than three, no reboot of a voter keeps the
quorum, and the gate's `disruptive` condition says so before any node changes: chalkctl refuses
the run unless `--allow-disruption` accepts the downtime, and then the gate passes without its
hook. `targetOnly` holds while the target is the only node that degrades the cluster's health.

### Play a reboot behind the gate

The flavor's scenarios run the descriptor and the hook table of the image on simulated nodes.
`quorum-gate.yaml` reboots cp-1, the leader, in a cluster of three control planes and a worker. It
scripts the answers of `etcd-quorum`: `RETRY` twice, as while another member is unhealthy, then
`OK`. Its trail keeps one line for the repeated answer:

<div class="course-trail" markdown>

```text
--8<-- "modules/k8s/sim/quorum-gate.golden"
```

</div>

The gate and the hand-off of the leadership ran on cp-2, another control plane. The reservation,
the drain and both release actions ran on cp-1 itself, which any control plane may do while it
runs. cp-1 does not hold the VIP, so `vip-release` and `vip-resume` did not run. A second scenario,
`upgrade-coordinators-first.yaml`, upgrades the whole cluster. It expects the waves cp-2, cp-1,
cp-3, w-1, because an earlier run left cp-2 cordoned, and no etcd step for the worker. The homework
runs it.

### What a failed run leaves

A run stops at the first node that fails. `uncordon`, `etcd-restart-release` and `vip-resume` are
`completion` actions, so the engine also runs them when a hold fails after its first action, or
when the run is stopped before the reboot is sent. The node is schedulable again, the reservation
is free, and the VIP's holder takes part in the election again. Any control plane can answer for
the first two, but only the holder itself for `vip-resume`. If the holder went down meanwhile, the
run reports that the node stays cordoned, although it is schedulable. A node whose boot fell back or
was not found healthy does stay cordoned, for an operator to look at, and its reservation ends with
its lease. Running the same command again continues from what the nodes run.

The add-ons need no step of their own. The agent applies them on every bootstrapped control plane
when its loop starts, so the first control plane that gets a new config moves kube-proxy's
DaemonSet to the new image.

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [A kubelet upgrade is an image upgrade](../upgrades.md#a-kubelet-upgrade-is-an-image-upgrade)
   and [Each node reports the versions it runs](../upgrades.md#each-node-reports-the-versions-it-runs),
   3 minutes. Look for where the descriptor reads a node's versions from.
2. [The plan hook holds the API server to the skew policy](../upgrades.md#the-plan-hook-holds-the-api-server-to-the-skew-policy),
   4 minutes. Look for the one refusal that a flag lifts, and when.
3. [Stages from a plan hook](https://chalkos.dev/how-it-works/node/upgrades/#stages-from-a-plan-hook),
   on the site of chalkos, 6 minutes. Look for the node whose image answers the plan, and why it
   is that one.
4. [The control plane rolls out through config](../upgrades.md#the-control-plane-rolls-out-through-config),
   4 minutes. Look for what the `delivered` gate checks on a control plane and on a worker.
5. [Control planes reboot first, one at a time](../upgrades.md#control-planes-reboot-first-one-at-a-time),
   4 minutes. Look for the lines of the example that the engine prints while the node is down.
6. [etcd keeps its quorum while a control plane reboots](../upgrades.md#etcd-keeps-its-quorum-while-a-control-plane-reboots)
   and [One etcd member restarts at a time](../upgrades.md#one-etcd-member-restarts-at-a-time),
   6 minutes. Look for what the reservation protects that the gate alone does not.
7. [A control plane's agent drains each node](../upgrades.md#a-control-planes-agent-drains-each-node),
   3 minutes. Look for the pods a drain keeps, and for how a run knows which cordon is its own.

## In the code

| Mechanism | Code |
| --- | --- |
| Roles, order, health, phases and flags of the descriptor | `modules/k8s/orchestration.nix` |
| The hooks a run calls, each with its role and its arguments | `modules/k8s/hooks.nix` |
| The scenarios that run the descriptor on simulated nodes | `modules/k8s/sim` |
| The kubelet release of each minor's image | `modules/k8s/releases.nix` |
| The plan's version checks and stages, the quorum decision, the `delivered` gate | `pkg/rollout` |
| The hook program: it reads the arguments and asks the agent over its socket | `pkg/hooks/rollout.go`, `pkg/hooks/etcd.go` |
| The versions a node reports | `pkg/agent/facts.go` |
| Cordon, eviction and uncordon | `pkg/agent/drain.go` |
| The restart reservation of a reboot and its release | `pkg/agent/restart.go`, `pkg/agent/restartlock.go` |
| The hand-off of etcd's leadership | `pkg/kubernetes/etcd/etcd.go` |

The decisions in `pkg/rollout` are pure functions of what a hook read, so their tests need no
cluster.

## Check yourself

Answer each question before you open it.

??? question "A cluster has two control planes. An operator runs `chalkctl upgrade`. What happens?"

    chalkctl refuses the run before any node changes. Both control planes are voters, and two
    voters need both for a quorum, so the gate's `disruptive` condition holds. The refusal gives
    the reason: `etcd loses its quorum while cp1 reboots, and the cluster's API is down meanwhile`.
    With `--allow-disruption` the run goes on and the gate passes without its hook. No reservation
    is taken either, because with fewer than three voters it would protect nothing.

??? question "cp1 is back from its reboot and its Node is Ready, but its etcd member still catches up. Can cp2 go down?"

    No, and three things say so. `etcd-restart-release` answers `RETRY` until cp1's member is a
    healthy voter, so cp1's wave does not end. The cluster's health between the waves expects
    every voter healthy, for a minute. And cp2's own gate counts the member of the node that
    holds the reservation as unhealthy, so it would find one healthy voter where it needs two.

??? question "Every control plane runs the API server 1.37.3. An operator upgrades a worker to an image whose kubelet is 1.38.0. What does the plan hook answer?"

    It denies the run with the reason `KUBELET_NEWER`. The run changes no API server, so the
    hook only compares each new kubelet with the oldest API server the control planes run. Its
    message names the worker and that control plane, and says to name the new release's images
    in the `Cluster` document and to deliver it with `chalkctl config apply` first.

??? question "Why does the gate ask another control plane, while `drain` may run on the node that is drained?"

    The gate's answer must describe the cluster without the target, so the descriptor selects
    any member among the coordinators whose name is not the target's. The drain only needs
    Kubernetes credentials and a running agent, which every control plane has, the target
    included: its API server still answers until the reboot.

??? question "A certificate renewal is about to restart cp3's etcd member while cp1 drains for its reboot. What stops two members from being down at once?"

    The reservation. `etcd-restart-reserve` took the key `/chalkos/k8s/etcd-restart` in cp1's
    name before the drain, and a renewal takes the same key before it restarts a member. cp3's
    renewal waits until cp1 is back and `etcd-restart-release` deleted the key, or until the
    lease of 30 minutes ends it.

## Homework

Each exercise stands alone. They need a checkout of chalkos-k8s and Nix, and no virtual machine.
The first three use chalksim with the flavor's descriptor and hook table. Build it once, from the
root of the checkout. The first build takes a few minutes:

```sh
mkdir /tmp/course
nix build -o /tmp/course/chalksim .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalksim
/tmp/course/chalksim/bin/chalksim run modules/k8s/sim
```

The last command runs every scenario of the flavor and prints `PASS`.

### Observe: the trail of an upgrade

About 10 minutes. `upgrade-coordinators-first.yaml` upgrades three control planes and a worker.
Write down, before you run it: the waves, the node that answers each step of cp-2, and the steps
w-1 skips. Then copy the scenario, ask for its trail in a golden file and run it:

```sh
mkdir /tmp/course/upgrade
cp modules/k8s/sim/upgrade-coordinators-first.yaml modules/k8s/sim/controlplane.yaml \
  modules/k8s/sim/worker.yaml /tmp/course/upgrade/
echo 'golden: upgrade.golden' >> /tmp/course/upgrade/upgrade-coordinators-first.yaml
/tmp/course/chalksim/bin/chalksim run --update /tmp/course/upgrade
cat /tmp/course/upgrade/upgrade.golden
```

??? success "The trail, without cp-3's wave"

    ```text
    wave 1: cp-2
    wave 2: cp-1
    wave 3: cp-3
    wave 4: w-1
    cluster: health OK
    plan: k8s/plan on cp-1 (running image), descriptor sha256:d2f9a95c9ef8…
    cluster: settle 1m: OK
    cp-2: installing k8s-next, which it pulls from registry.test/k8s-next
    cp-2: installed k8s-next, staged as chalkos_2.efi
    cp-2: beforeReboot gate etcd-quorum on cp-1: OK ""
    cp-2: beforeReboot action etcd-restart-reserve on cp-1: OK ""
    cp-2: beforeReboot action drain on cp-1: OK ""
    cp-2: activated k8s-next, which boots next as chalkos_2+3.efi
    cp-2: rebooting into k8s-next
    cp-2: ready gate node-ready on cp-2: OK ""
    cp-2: runs k8s-next, found healthy
    cp-2: afterReboot action uncordon on cp-1: OK ""
    cp-2: afterReboot action etcd-restart-release on cp-1: OK ""
    cluster: settle 1m: OK
    cp-1: installing k8s-next, which it pulls from registry.test/k8s-next
    cp-1: installed k8s-next, staged as chalkos_2.efi
    cp-1: beforeReboot gate etcd-quorum on cp-2: OK ""
    cp-1: beforeReboot action etcd-restart-reserve on cp-1: OK ""
    cp-1: beforeReboot action etcd-move-leader on cp-2: OK ""
    cp-1: beforeReboot action drain on cp-1: OK ""
    cp-1: activated k8s-next, which boots next as chalkos_2+3.efi
    cp-1: rebooting into k8s-next
    cp-1: ready gate node-ready on cp-1: OK ""
    cp-1: runs k8s-next, found healthy
    cp-1: afterReboot action uncordon on cp-1: OK ""
    cp-1: afterReboot action etcd-restart-release on cp-1: OK ""
    cluster: settle 1m: OK
    …
    w-1: installing k8s-next, which it pulls from registry.test/k8s-next
    w-1: installed k8s-next, staged as chalkos_2.efi
    w-1: beforeReboot action drain on cp-1: OK ""
    w-1: activated k8s-next, which boots next as chalkos_2+3.efi
    w-1: rebooting into k8s-next
    w-1: ready gate node-ready on w-1: OK ""
    w-1: runs k8s-next, found healthy
    w-1: afterReboot action uncordon on cp-1: OK ""
    cluster: settle 1m: OK
    upgraded 4 nodes to k8s-next
    run Succeeded
    ```

    The digest in the `plan` line differs with every change of the hook program, which is why
    the repository keeps no golden file for this scenario. The scenario gives the plan hook's
    answer, which has no stages, so the waves come from `order`. cp-2 goes first, because its
    facts say that an earlier run left it cordoned. Its steps run on cp-1, the first member among
    the control planes, and the gate too, because cp-1 is another control plane then. cp-2 has no
    `etcd-move-leader`, because cp-1 leads. cp-1 hands the leadership away in its own wave.

### Change: refuse a drain

About 10 minutes. Make the drain of the worker fail, as it does for a pod with an emptyDir volume,
and predict whether the worker ends cordoned. The commands copy `quorum-gate.yaml`, drop its
scripted answers and expectations, reboot `w-1` in place of `cp-1` and script the hook `drain`:

```sh
mkdir /tmp/course/drain
cp modules/k8s/sim/quorum-gate.yaml modules/k8s/sim/controlplane.yaml \
  modules/k8s/sim/worker.yaml /tmp/course/drain/
sed -i -e '/^hooks:/,$d' -e 's/nodes: \[cp-1\]/nodes: [w-1]/' \
  /tmp/course/drain/quorum-gate.yaml
cat >> /tmp/course/drain/quorum-gate.yaml <<'EOF'
hooks:
  - hook: drain
    answers: ["DENIED EMPTYDIR_VOLUMES pod default/cache has an emptyDir volume"]
golden: drain.golden
EOF
/tmp/course/chalksim/bin/chalksim run --update /tmp/course/drain/quorum-gate.yaml
cat /tmp/course/drain/drain.golden
```

??? success "The trail"

    ```text
    wave 1: w-1
    cluster: health OK
    cluster: settle 1m: OK
    w-1: beforeReboot action drain on cp-1: DENIED k8s/EMPTYDIR_VOLUMES "pod default/cache has an emptyDir volume"
    w-1: afterReboot action uncordon on cp-1: OK ""
    run Failed: cp-1: drain on cp-1 denied it: k8s/EMPTYDIR_VOLUMES: pod default/cache has an emptyDir volume
    ```

    The drain cordons the node before it finds the pods it must not evict. Its denial fails the
    hold, and the engine runs the phase's `completion` actions, so `uncordon` releases the worker
    again. Nothing rebooted. `--set k8s.deleteEmptyDir=true` reaches the hook as the argument
    `deleteEmptyDir`, through the descriptor's flag of that name.

### Change: two control planes in one wave

About 10 minutes. In `modules/k8s/orchestration.nix`, set `maxParallel = 2;` in the second entry of
`order`, which takes the control planes that are not cordoned. Predict which line of
`upgrade-coordinators-first.yaml` catches the change. Then build chalksim again and run the
scenario:

```sh
nix build -o /tmp/course/chalksim .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalksim
/tmp/course/chalksim/bin/chalksim run modules/k8s/sim/upgrade-coordinators-first.yaml
```

??? success "The failure"

    ```text
    --- FAIL: TestChalksim (0.09s)
        --- FAIL: TestChalksim/upgrade-coordinators-first (0.09s)
            chalksim_test.go:66: expectation 0, waves of run upgrade : [[cp-2] [cp-1] [cp-3] [w-1]]: stage upgrade planned [[cp-2] [cp-1 cp-3] [w-1]]
    FAIL
    ```

    The scenario's `waves` expectation fails. Often the `order` expectation fails too and prints
    a second line, because cp-1 and cp-3 now reboot in one wave, in either order. The simulated
    hooks answer from the scenario's facts, so nothing else stops the wave here. On real nodes
    the reservation does, because only one of the two nodes gets it. The other's gate counts the
    holder's member as unhealthy, and its `etcd-restart-reserve` answers `RETRY` while another
    node holds the reservation. Undo the change before you go on.

### Read: the quorum decision

About 10 minutes. Read `KeepsQuorum` in `pkg/rollout/quorum.go` and the table of `TestQuorum` in
`pkg/rollout/quorum_test.go`. Answer before you run anything: etcd has five voters, and two of the
four others are down. What does the gate answer for a reboot of `cp1`? And why does a cluster of
one voter get `OK`?

Check the first answer with a case of your own. Add this line to the table, run the test, and
correct the expectation from the failure it prints:

```go
"five, two others down": {down(voters("cp1", "cp2", "cp3", "cp4", "cp5"), "cp4", "cp5"), QuorumArgs{"cp1", true}, hookv1.RunResponse_RESULT_OK, 0, "?"},
```

```sh
nix develop --command go test ./pkg/rollout -run TestQuorum
```

??? success "The answers"

    ```text
    --- FAIL: TestQuorum (0.00s)
        --- FAIL: TestQuorum/five,_two_others_down (0.00s)
            quorum_test.go:66: Quorum = RESULT_RETRY after 5s "without cp1 etcd has 2 healthy voters of 5, fewer than the 3 its quorum needs; cp4: context deadline exceeded; cp5: context deadline exceeded", want RESULT_OK after 0s "?"
    ```

    Five voters need three for a quorum. The rebooting voter still counts as a voter, so the two
    healthy others are one short, and the gate answers `RETRY` with a delay of 5 seconds. With
    one voter, no answer of the hook could keep the quorum. The hook answers `OK` with a message,
    and the descriptor's `disruptive` condition decides: the operator accepts the downtime with
    `--allow-disruption`, or the run is refused.

To see both runs on real nodes, follow [Upgrade Kubernetes](../../k8s/upgrade-kubernetes.md) on
a lab. That needs virtual machines.

## Next

[The agent, the hooks and operations](the-agent-the-hooks-and-operations.md) is chapter 7. It
follows a hook's call from chalkd to the agent's socket, and shows how the same hooks serve the
operations that an operator runs.

To go deeper from here:

- [Certificates and kubeconfigs](certificates-and-kubeconfigs.md) covers the renewal that shares
  the restart reservation with a reboot.
- [Upgrade Kubernetes](../../k8s/upgrade-kubernetes.md) is the operator's guide to both runs.
- [Orchestrate a flavor](https://chalkos.dev/reference/orchestration/) lists every element of a
  descriptor.
