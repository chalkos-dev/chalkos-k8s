---
title: "Rotating the Kubernetes CAs"
description: "A deep dive of the course: how one rotation replaces the four Kubernetes CAs phase by phase, what each node restarts in its turn, and what the finish waits for"
---

# Rotating the Kubernetes CAs

A deep dive of [the course](../index.md#the-course), to read after
[chapter 4](certificates-and-kubeconfigs.md) and
[chapter 7](the-agent-the-hooks-and-operations.md). It takes about 50 minutes: 20 for this page
and 30 for its readings. The homework is optional.

## The problem

Every certificate of a cluster chains to one of four CAs: the Kubernetes CA, the front-proxy CA,
the etcd CA and the kubelet serving CA. Kubernetes keeps no revocation list for client
certificates, so an admin kubeconfig stays valid until it expires or its CA is gone. A rotation
replaces the CAs. It answers a leaked key, and it is the one way to take a kubeconfig back.

The CAs cannot change in one move, because every party holds its own copy. The API server, etcd
and the controller-manager read their CA files when they start, and so does every kubelet. A
kubeconfig on an operator's disk carries the CA, and so does the `ca.crt` that a pod mounts. A
control plane that restarts its static pods takes an etcd member down. A rotation restarts
no workload of the cluster's users.

A rotation therefore has to settle the order in which the parties learn of the new CAs, who
restarts what, how a party that holds the old CA alone keeps working in between, and when the old
CAs may go.

## The picture

Six ideas carry the rotation:

- One rotation replaces the four CAs in four phases. The flavor declares the CAs as one group,
  `cas`, so `chalkctl rotate lab/cas` makes four new CAs at once. The engine of chalkos takes
  every rotation through the phases accept, switch, refresh and finish, as
  [Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/), a
  deep dive of the chalkos course, explains. In the accept every node trusts the new CAs besides
  the old ones, in the switch the new CAs issue, and the finish removes the old ones.
- A delivery is a node's whole part. Each phase reaches a node as a delivery of its materials.
  The change restarts the kubelet and `k8s-prepare.service`, which issues the control plane's
  whole certificate set again, as at a boot. A static pod's manifest carries a hash of the files
  the pod mounts, so the kubelet replaces each pod whose files changed.
- The control planes take turns. A restart takes an API server and an etcd member down, so the
  control planes take each phase one at a time. Each counts once the gate `components-current`
  finds its Node Ready and its control-plane pods Ready on the new files. The workers follow side
  by side: their kubelets restart and their pods keep running.
- Pods read the Kubernetes CA from `kube-root-ca.crt`. Only the leading controller-manager
  publishes this ConfigMap, from the CA file it read at its start, and its lease does not follow
  the turns. In the last control plane's turn every other controller-manager already runs on the
  phase's CAs, so whichever leads publishes the right ones. The hook `restart-addons` therefore
  runs in that turn alone, and restarts the workloads that chalkd applied. The pods of the
  cluster's users stay as they are.
- A cross certificate carries old clients over the switch. When the rotation begins, the old
  Kubernetes CA signs a certificate for the new one. From the switch to the finish the API server
  sends it after its own certificate, so a client that trusts the old CA alone still verifies
  the API server.
- The finish waits for two guards. `outputs` holds while a kubeconfig that chalkctl wrote to a
  file is of the old CA, and `podsTrustCA` while a running pod may trust the old CA alone. A
  guard that holds does not fail the rotation: chalkctl prints it and ends, and `--resume` asks
  again.

The figure shows every place that holds a Kubernetes CA in a cluster of two control planes and a
worker. Step through one rotation.

<figure class="course-figure" id="fig-rotate-phases">
--8<-- "docs/how-it-works/course/figures/rotate-phases.svg"
<figcaption>A rotation of the cluster's CAs, from the node's materials to the pods.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-rotate-phases" markdown>

1. Before the rotation, one CA of each kind issues and is trusted. Each party holds its own copy
   of the Kubernetes CA: the files of the control planes, the kubelet of the worker, the
   kubeconfig, and each pod through `kube-root-ca.crt`.
   { data-lit="kubeconfig cp1 cp2 w1 rootca addons pod" }
2. `chalkctl rotate lab/cas --secrets=lab.json` begins the rotation in the secrets file. It makes
   four new CAs, has the old Kubernetes CA sign the cross certificate for the new one, and
   records the accept phase. No node holds anything new yet.
   { data-lit="secrets" data-text="ctl-phase='rotation lab/cas: accept' s-accepts='accepted besides: the new CAs' s-cross='cross certificate: old CA signs new CA'" }
3. The accept reaches cp-1 as a delivery. `k8s-prepare` writes every CA file as a bundle of the
   old and the new CA, and issues the leaf certificates from the old CAs as before. The static
   pods restart with the bundles. chalkctl asks the gate `components-current` until cp-1 is
   whole again, and only then goes on to cp-2.
   { data-lit="f-cp1 cp1" data-text="cp1-trust='trusts: old and new CAs' cp1-note='static pods: restarted, gate OK'" }
4. cp-2 is the last control plane, so its turn has one step more. After the delivery, the hook
   `restart-addons` waits until `kube-root-ca.crt` holds both CAs in every namespace of an
   add-on. Then it restarts the workloads that chalkd applied and waits for their rollouts. The
   new pods read both CAs.
   { data-lit="f-cp2 cp2 f-publish rootca f-addons addons" data-text="cp2-trust='trusts: old and new CAs' cp2-note='static pods: restarted, gate OK' rootca-holds='holds: the old and the new Kubernetes CA' addons-read='read at their start: old and new CA' addons-note='restarted in the accept, by cp-2'" }
5. The worker receives its share: the certificates of the two CAs it has to trust. Its kubelet
   restarts with both. Every node has applied the accept now, and chalkctl records the time as
   `rotation.accepted`. The pod of `default/report` started before it and may hold the old CA
   alone.
   { data-lit="f-w1 w1 secrets pod" data-text="w1-trust='trusts: old and new CAs' w1-note='kubelet: restarted' ctl-phase='rotation lab/cas: accept applied' pod-note='started before the accept was applied'" }
6. The switch exchanges the roles in the secrets file: the new CAs issue and the old ones are
   accepted. The control planes take the delivery in turn again. Each issues every leaf from the
   new CAs, and its API server sends the cross certificate after its own. cp-2 restarts the
   add-ons a second time. Their pods trust the same two CAs as before, and now they start after
   `rotation.accepted`, which keeps them off the list of step 9.
   { data-lit="secrets f-cp1 f-cp2 cp1 cp2 f-addons addons" data-text="ctl-phase='rotation lab/cas: switch' s-issues='issue: the new CAs' s-accepts='accepted besides: the old CAs' cp1-trust='trusts: new and old CAs' cp2-trust='trusts: new and old CAs' cp1-issues='issues from: the new CAs' cp2-issues='issues from: the new CAs' cp1-serves='API server serves: leaf and cross' cp2-serves='API server serves: leaf and cross' addons-note='restarted again in the switch, by cp-2'" }
7. Two clients cross the switch without a change of their own. The kubeconfig trusts the old CA
   alone and verifies the API server through the cross certificate, and the API server still
   accepts its certificate of the old CA. The worker gets a kubelet client certificate of the
   new CA in its delivery, because chalkctl issues that leaf from the CA that issues.
   { data-lit="f-kc kubeconfig f-w1 w1" data-set="kubeconfig=trusted f-kc=trusted" data-text="kc-note='verifies through the cross' w1-trust='trusts: new and old CAs' w1-client='kubelet client: of the new CA'" }
8. The refresh delivers no new value. Once every node holds its materials, the hook
   `renew-kubelet-serving` runs on every node. The agent removes the kubelet's serving
   certificate and restarts the kubelet, which requests a new one. The controller-manager signs
   it with the new kubelet serving CA.
   { data-lit="f-cp1 f-cp2 f-w1 cp1 cp2 w1 secrets" data-text="ctl-phase='rotation lab/cas: refresh applied' w1-serving='kubelet serving: of the new CA' w1-note='kubelet: renews its serving cert'" }
9. Before the finish, chalkctl asks the guards. `outputs` finds the kubeconfig in its record of
   written files. The hook `pods-trust-ca` lists the running pods that mount `kube-root-ca.crt`
   and started before `rotation.accepted`, and answers DENIED with their names. chalkctl prints
   both guards and ends.
   { data-lit="secrets kubeconfig pod" data-set="pod=bad" data-text="g-title='guards of the finish: 2 hold' g-outputs='outputs: 1 kubeconfig derives from ca' g-pods='podsTrustCA: DENIED NEEDS_RESTART'" }
10. The operator runs the command that `outputs` printed, which writes the kubeconfig again. The
    owner of `default/report` restarts the Deployment, and its new pod reads both CAs.
    `chalkctl rotate lab/cas --resume` asks the guards again, and both pass. The new kubeconfig
    still trusts the old CA besides the new one. chalkctl lists it again after the finish, and
    the same command then drops the old CA from it.
    { data-lit="kubeconfig f-pod pod secrets" data-set="kubeconfig=active pod=active" data-text="kc-age='written again after the switch' kc-trust='trusts: new and old CA' kc-cert='certificate: of the new CA' kc-note='verifies without the cross' pod-read='read at its start: old and new CA' pod-note='restarted by its owner' g-title='guards of the finish: all pass' g-outputs='outputs: the kubeconfig is refreshed' g-pods='podsTrustCA: OK'" }
11. The finish removes the old CAs and the cross certificate from the secrets file. The control
    planes take the last delivery in turn, the worker follows, and cp-2 restarts the add-ons a
    third time, once `kube-root-ca.crt` holds the new CA alone. A copy of the kubeconfig from
    before the rotation is refused now, and it no longer verifies the API server.
    { data-lit="secrets f-cp1 f-cp2 f-w1 cp1 cp2 w1 f-publish rootca f-addons addons" data-text="ctl-phase='rotation lab/cas: finished' s-accepts='accepted besides: nothing' s-cross='cross certificate: removed' cp1-trust='trusts: the new CAs' cp2-trust='trusts: the new CAs' cp1-serves='API server serves: its leaf' cp2-serves='API server serves: its leaf' w1-trust='trusts: the new CAs' rootca-holds='holds: the new Kubernetes CA' addons-read='read at their start: the new CA' addons-note='restarted in the finish, by cp-2'" }

</div>

### Play a rotation

`modules/k8s/sim/rotate-cas.yaml` simulates the rotation on cp-1, cp-2 and w-1. The nodes are
simulated: each answers a hook with an empty `OK` unless the scenario scripts an answer, as it
does for the gate of cp-2. The trail therefore shows the engine's half, which is the order of the
deliveries and the calls. Play it line by line.

<div class="course-trail" markdown>

```text
--8<-- "modules/k8s/sim/rotate-cas.golden"
```

</div>

A line `cp-2: hooks[0] restart-addons` appears in the accept, the switch and the finish, and
never for cp-1. The refresh has none: the engine runs a turn's `hooks` only in the phases that
change the materials. The worker's line comes after the control planes of each phase, and names
no hook. The three `refresh` lines are the kubelets' serving certificates. No guard holds here,
because the simulated `pods-trust-ca` answers `OK`.

### A restart that fails

`restart-addons` works through the Kubernetes API, so it can fail while the node is in order:
the agent does not answer, or a rollout outlasts the hook's ten minutes. By then cp-2 holds the
phase's materials and its static pods are Ready. A gate that looks at the node alone would let
the phase pass, with add-on pods that read the ConfigMap of the phase before.

Two things close this gap. The restart writes the annotation `chalkos.dev/root-cas` into each pod
template, a digest of the CAs that the control plane trusted then, the issuing one first. The gate
of the last control plane gets the argument `addons`, and answers RETRY while a workload's annotation differs from
the digest of the node's CAs now. When the rotation is taken up again, the engine first asks
whether cp-2 is through its turn. The gate's RETRY says it is not, so the engine runs the turn
again: the delivery, which changes nothing, the hook and the gate.

In the switch a control plane trusts the same two CAs as in the accept, but the new one issues. The
digest covers the order of the CAs, so it differs in every phase that restarts the add-ons.

The annotation says that a restart began, not that it ended, and it goes with its Deployment when
someone deletes that and keeps the pods. So the agent also marks the pods themselves. Before it
changes a pod template, it puts the label `chalkos.dev/replace` on the pods that the restart has to
replace. The label ends with its pod, and the new pods do not have it. While a pod with the label
runs, the gate answers RETRY. A repeated `restart-addons` leaves a rollout that still replaces these
pods to its controller and waits for it. If no add-on replaces a pod any more, the hook names the
pod and answers RETRY until someone deletes it.

`modules/k8s/sim/rotate-cas-restart-fails.yaml` scripts the first call of `restart-addons` on
cp-2 to fail. A failed call prints no line, so the trail of cp-2 begins with the gate:

<div class="course-trail" markdown>

```text
--8<-- "modules/k8s/sim/rotate-cas-restart-fails.golden"
```

</div>

On real nodes chalkctl stops at the failed hook with its error, and
`chalkctl rotate lab/cas --resume` goes on from the gate's RETRY. The simulator goes on by
itself.

### The other two rotations

The flavor declares two more rotations, of keys that only the control planes hold. Both take the
control planes in turn behind the same gate, and differ from `cas` after the switch:

- `serviceAccountKey` runs `restart-addons` as its `refresh`, once, so that the add-ons' pods
  get tokens of the new key. Its finish waits for `finishAfter`, the longest lifetime of a token,
  counted from the switch, and for the guard `tokensCurrent`. The guard answers RETRY while a
  kubelet has yet to renew a pod's token, and DENIED `RECREATE` for a token Secret from before
  the switch, which nothing signs again.
- `encryptionKey` runs `reencrypt-secrets` as its `refresh`, which writes every encrypted object
  again under the new key. Its guard `encryptedCurrent` holds while etcd has an object of
  another key. A RETRY of this guard runs the refresh again, and `--finish-now` does not pass
  it, because the finish would make those objects unreadable.

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [Each node holds the materials of its type](../certificates.md#each-node-holds-the-materials-of-its-type),
   3 minutes. Look for the two CAs a worker trusts, and for the one leaf it receives.
2. [A rotation replaces the Kubernetes CAs and keys](../certificates.md#a-rotation-replaces-the-kubernetes-cas-and-keys),
   8 minutes. Look for the table of the guards, and for the Kubernetes CAs that rotate without a
   cross certificate.
3. [Kubelets renew their own certificates](../certificates.md#kubelets-renew-their-own-certificates),
   4 minutes. Look for who signs a kubelet's serving certificate and who approves the request,
   and for the directory that holds both certificates of a kubelet.
4. [Rotate the Kubernetes CAs](../../k8s/rotate-kubernetes-cas.md#rotate-the-kubernetes-cas),
   6 minutes. Look for the lines chalkctl prints when the guards hold, and for what
   `--finish-now` costs.
5. [If something goes wrong](../../k8s/rotate-kubernetes-cas.md#if-something-goes-wrong),
   2 minutes. Look for the failure that follows a guard passed with `--finish-now`.
6. [Keep kubeconfigs current through a rotation](../../k8s/kubeconfig.md#keep-kubeconfigs-current-through-a-rotation),
   3 minutes. Look for the kubeconfigs that `outputs` cannot know.
7. [What does the finish wait for?](https://chalkos.dev/operate/rotations/#what-does-the-finish-wait-for),
   4 minutes. Look for the three kinds of guard, and for what chalkctl does with each answer of
   a hook.

## In the code

The whole rotation of the CAs is one entry of the descriptor. `inTurn` gives it the turns of the
control planes and their gate, and `lastControlPlane` is true for the last control plane of the
cluster files:

```nix title="modules/k8s/rotations.nix"
--8<-- "modules/k8s/rotations.nix:cas"
```

The cross certificate is served only while it is of use. In the accept, the API server's own
certificate is still the old CA's, and the cross certificate certifies another key:

```go title="pkg/kubernetes/pki/secrets.go"
--8<-- "pkg/kubernetes/pki/secrets.go:cross"
```

The module holds what is declared, and the Go packages hold what runs:

| Part | Where |
| --- | --- |
| The three rotations: turns, hooks, gates and guards | `modules/k8s/rotations.nix` |
| The materials, the group `cas` and each node type's share | `modules/k8s/secrets.nix` |
| The effect that restarts `k8s-prepare` and the kubelet when the materials change | `modules/k8s/node.nix` |
| The CA bundles and the certificate set of a control plane | `pkg/kubernetes/pki/controlplane.go` |
| The hash that restarts a static pod | `CertificatesAnnotation` in `pkg/kubernetes/manifests/manifests.go` |
| The kubelet's CA file and its client certificate | `installKubeletClient` in `pkg/kubernetes/node/kubelet.go` |
| The hooks' answers | `pkg/hooks/rotation.go`, and `componentsCurrent` in `pkg/hooks/rollout.go` |
| The restart of the add-ons, its annotation and its label | `pkg/agent/rotation_addons.go` |
| The kubelet's new serving certificate | `pkg/agent/rotation_kubelet.go` |
| The pods and tokens that the guards name | `pkg/agent/rotation_observations.go` |
| The rewrite of the encrypted objects | `pkg/agent/rotation_encryption.go` |
| The record that the guard `outputs` reads | `derivesFrom` in `modules/k8s/operations.nix` |
| The rotations as simulations | `modules/k8s/sim/rotate-*.yaml` |
| The engine: phases, turns and guards | `pkg/sdk/rotation` of chalkos |

## Check yourself

??? question "The leading controller-manager runs on cp-1. Why would a restart of the add-ons in cp-1's turn of the finish not be enough?"

    In cp-1's turn the leader restarts, and the lease may pass to cp-2, whose controller-manager
    still runs on the bundle of the old and the new CA. It publishes both again. The add-ons
    would have restarted with a `kube-root-ca.crt` that still holds the old CA, and nothing
    would restart them once it is gone. In the last turn every controller-manager that can take
    the lease runs on the new CA alone.

??? question "A CronJob starts a pod during the accept, after cp-1's turn and before cp-2's. The pod still runs at the finish. What does the rotation do with it?"

    `pods-trust-ca` names it. The pod started before `rotation.accepted`, and at its start the
    ConfigMap may have held the old CA alone. The guard cannot know what the pod read, so it
    goes by the start time. The finish waits until the pod ends or is deleted, or until the
    operator passes the guard with `--finish-now`.

??? question "An operator copies admin.kubeconfig to a laptop before the rotation. What happens to the copy at the switch and at the finish?"

    At the switch nothing changes for it. It verifies the API server through the cross
    certificate, and the API servers trust the old CA besides the new one, so they accept its
    client certificate. The guard `outputs` does not know the copy, because chalkctl records
    only the files it wrote. At the finish the copy stops working both ways: the API server no
    longer sends a chain to the old CA, and it no longer trusts the certificate's issuer.

??? question "The finish passed `podsTrustCA` with `--finish-now`. Which programs fail, and with what?"

    The programs in the named pods that read `ca.crt` once at their start and call the API
    server. From the finish the API server sends its certificate without the cross certificate,
    so these programs find no chain to the old CA and fail the TLS handshake. The pods keep
    running and serve their own clients. A restart of each workload repairs it.

??? question "Why does the worker need no hook for its kubelet's client certificate, and one for the serving certificate?"

    chalkctl issues the client certificate from the Kubernetes CA and delivers it with the
    worker's materials, so the delivery of the switch replaces it. The serving certificate comes
    from inside the cluster: the kubelet requests it and the controller-manager signs it. No
    delivery carries it, so the hook `renew-kubelet-serving` makes the kubelet request a new one
    after the switch, while the API servers still trust the old kubelet serving CA.

## Homework

Each exercise stands alone. They need a checkout of chalkos-k8s and Nix, and no virtual machine.
Run the commands in the development shell, which `nix develop` opens.

### Observe: three control planes and a pod from before

About 15 minutes. The exercise needs chalksim with the flavor's descriptor and hook table. Build
it from the root of the checkout. The first build takes a few minutes:

```sh
mkdir -p /tmp/course
nix build -o /tmp/course/chalksim .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalksim
```

The commands below copy `rotate-cas.yaml`, drop its scripted answers and expectations, add a
third control plane, and script the guard's hook to name one pod at its first call. Write down,
before you run them: the node that restarts the add-ons, and the place of the guard's line in the
trail.

```sh
mkdir /tmp/course/rotate
cp modules/k8s/sim/rotate-cas.yaml modules/k8s/sim/controlplane.yaml \
  modules/k8s/sim/worker.yaml /tmp/course/rotate/
sed -i -e '/^hooks:/,$d' \
  -e 's/^      - {name: cp-2}$/      - {name: cp-2}\n      - {name: cp-3}/' \
  /tmp/course/rotate/rotate-cas.yaml
cat >> /tmp/course/rotate/rotate-cas.yaml <<'EOF'
hooks:
  - hook: pods-trust-ca
    answers:
      - "DENIED NEEDS_RESTART restart the pods that started before every node accepted the new Kubernetes CA (1 pod): default/report-7c9f5d-x2lq"
      - OK every running pod trusts the new Kubernetes CA
golden: rotate.golden
EOF
/tmp/course/chalksim/bin/chalksim run --update /tmp/course/rotate/rotate-cas.yaml
cat /tmp/course/rotate/rotate.golden
```

??? success "The trail, without the accept and the switch of cp-1 and cp-2"

    ```text
    lab/cas: the accept phase
    …
      cp-3: hooks[0] restart-addons on cp-3: OK ""
      cp-3: gate components-current on cp-3: OK ""
      cp-3 applied the accept phase
      w-1 holds its materials as the secrets have them
    lab/cas: every node applied the accept phase
    lab/cas: the switch phase
    …
      cp-3: hooks[0] restart-addons on cp-3: OK ""
      cp-3: gate components-current on cp-3: OK ""
      cp-3 applied the switch phase
      w-1 holds its materials as the secrets have them
    lab/cas: every node applied the switch phase
    lab/cas: the refresh phase
      cp-1: gate components-current on cp-1: OK ""
      cp-1 applied the refresh phase
      cp-2: gate components-current on cp-2: OK ""
      cp-2 applied the refresh phase
      cp-3: gate components-current on cp-3: OK ""
      cp-3 applied the refresh phase
      w-1 holds its materials as the secrets have them
      refresh renew-kubelet-serving on cp-1: OK ""
      refresh renew-kubelet-serving on cp-2: OK ""
      refresh renew-kubelet-serving on cp-3: OK ""
      refresh renew-kubelet-serving on w-1: OK ""
    lab/cas: every node applied the refresh phase
    the finish waits for podsTrustCA: restart the pods that started before every node accepted the new Kubernetes CA (1 pod): default/report-7c9f5d-x2lq
    lab/cas: the finish phase
      cp-1: gate components-current on cp-1: OK ""
      cp-1 applied the finish phase
      cp-2: gate components-current on cp-2: OK ""
      cp-2 applied the finish phase
      cp-3: hooks[0] restart-addons on cp-3: OK ""
      cp-3: gate components-current on cp-3: OK ""
      cp-3 applied the finish phase
      w-1 holds its materials as the secrets have them
    lab/cas: every node applied the finish phase
    rotation lab/cas is finished: every holder has the new value only
    ```

    cp-3 is the last control plane now, so the add-ons restart in its turn and cp-2 has no
    `hooks[0]` line. The guard is asked once the refresh is applied, and its line stands between
    the refresh and the finish. The simulator asks again by itself and gets the second scripted
    answer. On real nodes chalkctl ends at the guard's line, and the finish runs at the next
    `chalkctl rotate lab/cas --resume`.

### Read: which pods the guard names

About 15 minutes. Read `PodsTrustCA` in `pkg/agent/rotation.go`, and `podsTrustCA`,
`podsStartedBefore`, `runningPods` and `mountsRootCA` in `pkg/agent/rotation_observations.go`. Then
read the seven pods of `TestPodsTrustCA` in `pkg/agent/rotation_observations_test.go`. Answer from
the code:

1. The Job pod `a/done` started before the rotation and has completed. Why does the guard not
   name it?
2. A pod turns the mount of its service account off and mounts `kube-root-ca.crt` as a ConfigMap
   volume of its own. Does the guard name it?
3. The rotation began with a chalkos that does not record `rotation.accepted`. Which pod of the
   test does the guard then miss, and why is that the weaker answer?
4. The add-ons restart in the accept, which is before `rotation.accepted`. What keeps them off
   the guard's list?

??? success "Answers"

    1. `runningPods` leaves out the pods whose phase is Succeeded or Failed, and
       `podsStartedBefore` those without a start time. No program runs in them that could lose the
       API server.
    2. Yes. `mountsRootCA` looks for the ConfigMap by name, in a ConfigMap volume and in the
       sources of a projected volume such as `kube-api-access`. The test's pod `a/root-ca` is
       this case.
    3. `a/during-the-accept`. With no time recorded, the guard goes by the time the issuing
       Kubernetes CA was made, which is the begin of the rotation. A pod that started during the
       accept may have read `kube-root-ca.crt` before the controller-manager published the new
       CA, and the guard no longer names it.
    4. Their second restart, in the last control plane's turn of the switch. Their pods then
       start after `rotation.accepted`.

    Run the test to see it pass:

    ```sh
    go test ./pkg/agent -run 'TestPodsTrustCA$'
    ```

### Change: serve the cross certificate too early

About 10 minutes. `servingCross` returns nothing while the cross certificate certifies another
key than the issuing CA's. In `pkg/kubernetes/pki/secrets.go`, make that branch return the cross
certificate too: replace its `return "", nil` with `return s.CACross, nil`. Predict the phase in
which `TestAPIServerServesTheCrossCertificate` fails. Then run it:

```sh
go test ./pkg/kubernetes/pki -run 'TestAPIServerServesTheCrossCertificate$'
```

??? success "The failure"

    ```text
    --- FAIL: TestAPIServerServesTheCrossCertificate (0.01s)
        bundles_test.go:276: in the accept phase the API server serves 2 certificates, verified by the old CA: true
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki	0.015s
    FAIL
    ```

    A control plane holds the cross certificate from the accept on. In the accept the API
    server's certificate is still the old CA's, and the cross certificate certifies the new CA's
    key, so it is no part of the chain. A client verifies anyway, as `true` shows, and receives
    a certificate it has no use for. The test expects one certificate in the accept, two from the
    switch and one after the finish. Undo the change afterwards.

## Next

[The course](../index.md#the-course) lists the chapters and the other deep dives.

These pages go deeper:

- [Rotate the Kubernetes CAs and keys](../../k8s/rotate-kubernetes-cas.md) gives the operator's
  steps for the three rotations, and for a certificate that is about to expire.
- [Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/), a
  deep dive of the chalkos course, follows the engine through a rotation of the cluster CA.
- [Rotations in a flavor](https://chalkos.dev/build/flavor-rotations/) describes the
  fields `each`, `hooks`, `gate`, `refresh` and `finishGuards` that the descriptor's entry uses.
