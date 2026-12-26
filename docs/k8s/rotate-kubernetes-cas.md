---
title: "Rotate the Kubernetes CAs and keys"
description: "Replace the cluster's Kubernetes CAs, its service-account key and its encryption key phase by phase with chalkctl rotate, and take Kubernetes access away"
---

# Rotate the Kubernetes CAs and keys

This page is for an operator who replaces what the API server, etcd and the kubelets trust: after a
key may have leaked, to take Kubernetes access away, or before a CA expires. At the end every node
holds the new value alone, and every kubeconfig in use chains to the new CAs.

[`chalkctl rotate`](https://chalkos.dev/reference/cli/chalkctl_rotate/) rotates three targets of
the k8s flavor in a cluster, here `lab`:

| Target | What it replaces | What stops working after the finish |
| --- | --- | --- |
| `lab/cas` | The group of the cluster's four CAs: the Kubernetes CA, the front-proxy CA, the etcd CA and the kubelet serving CA, and the certificates they issued | Kubeconfigs whose certificate the old Kubernetes CA issued |
| `lab/serviceAccountKey` | The key the API server signs service-account tokens with | Tokens signed with the old key |
| `lab/encryptionKey` | The key the API server encrypts Secrets in etcd with | Nothing; etcd holds every encrypted object under the new key |

Each rotation runs the phases accept, switch, refresh and finish, as
[chalkos's rotations](https://chalkos.dev/how-it-works/node/certificates/) run them: accept
makes every holder trust the new value beside the old one, switch makes the new value issue or
sign, refresh renews what the old value issued, and finish removes the old value. Every node
confirms a phase before the next one starts. The control planes take each phase one at a time:
each counts once its components run on its new files, so the next one starts only while etcd and
the API servers are whole again.

A rotation does not pause between its phases. One command runs it through the refresh, and the
finish waits for the rotation's guards: what must be true before the old value can go, such as no
pod still trusting the old CA alone. While a guard holds, the command prints it with what to do
and exits. `chalkctl rotate <target> --resume` finishes the rotation once the guards pass, and
`--finish-now` finishes it at once, past every guard but one that keeps data readable.

## Before you begin

- You hold the secrets file, which the rotation updates in place and keeps the version from before
  as `<file>.prev`.
- Every node of the cluster runs and is reachable. Each phase waits until every node confirms it.
- No other rotation of the cluster runs. Each cluster runs one rotation at a time.
- kubectl and a kubeconfig, to restart workloads the guards name.

## Rotate the Kubernetes CAs

`cas` replaces the cluster's four CAs together. Kubeconfigs and workloads that talk to the API
server keep working through the switch, and the finish waits until they trust the new CA:

```mermaid
flowchart TD
    start["chalkctl rotate lab/cas"] --> accept["Accept: every node trusts both CAs; add-ons restart"]
    accept --> switch["Switch: the new CAs issue; the API server serves the cross certificate"]
    switch --> refresh["Refresh: every kubelet gets a serving certificate of the new CA"]
    refresh --> guards(["Guards: refresh the kubeconfigs, restart old pods"])
    guards -->|--resume| finish["Finish: every node trusts the new CAs alone"]
```

The rounded step is where you act. Start the rotation:

```sh
chalkctl rotate lab/cas --secrets=lab.json
```

In accept, each control plane in turn takes both CAs and restarts its components on its new files.
In the last control plane's turn, the rotation also restarts the workloads of chalkos-k8s's add-ons
and of the [`Addon`](../reference/kinds.md#addon) documents of every control plane, the
Deployments, DaemonSets and StatefulSets that chalkd applied, once `kube-root-ca.crt` in their
namespaces holds both CAs, because a pod reads its service account's CAs when it starts. Only the
leading controller-manager publishes `kube-root-ca.crt`, from the CAs it read when it started. By
the last turn every control plane runs on both CAs, so the add-ons get both CAs whichever
controller-manager leads. Workers trust both CAs.

The switch makes the new CAs issue on each control plane in turn, which restarts its components on
certificates of the new CAs, and the add-ons again in the last turn. The finish restarts them once
more in the last turn, so they stop trusting the old CA. The rotation's begin cross-signed the new
Kubernetes CA with the old one, and from the switch to the finish the API server serves that cross
certificate after its own. A client that trusts the old CA alone, such as a kubeconfig from before
the rotation or a pod that started before it, verifies the API server through it. Once every node
applied the refresh, every kubelet, the workers' included, requests a serving certificate that the
new kubelet serving CA signs, so the API server reaches the kubelets for `kubectl logs` and `exec`
after the finish.

The finish waits for two guards:

| Guard | Holds while | What passes it |
| --- | --- | --- |
| `outputs` | A kubeconfig that `chalkctl k8s kubeconfig` wrote to a file was issued by the old Kubernetes CA. chalkctl records each such file in `runs/<cluster>.outputs.json` beside the run record. | The command the guard prints, which writes the kubeconfig again. A kubeconfig that expired, or whose file is gone, no longer counts. |
| `podsTrustCA` | A running pod that mounts `kube-root-ca.crt` started before the accept phase was done. It may trust the old CA alone and lose the API server at the finish. It expects to pass within 30 minutes. If the rotation began with a chalkos version before 0.40.0, it names only the pods that started before the new CA was made. | Restarting or deleting the pods it names. After a rotation that began with an older version, also restart the pods that started during its accept phase. |

A rotation on a cluster with a recorded kubeconfig and one pod of its own stops at the guards,
here with the file paths shortened:

```console
$ chalkctl rotate lab/cas --secrets=lab.json
lab.json records rotation lab/cas; …
lab/cas: the accept phase
  cp1: hooks[0] restart-addons on cp1: OK "restarted 4 workloads"
  cp1: gate components-current on cp1: OK "its components are current, and the add-ons restarted with the current CAs"
  cp1 applied the accept phase
  w1 applied the accept phase
lab/cas: every node applied the accept phase
lab/cas: 1 output derives from ca, which issues from its new value now; refresh it before the finish:
  chalkctl run k8s kubeconfig --cluster lab --user admin --validity 8h --kubeconfig /home/op/lab/admin.kubeconfig --overwrite --secrets lab.json
lab/cas: the switch phase
  …
lab/cas: every node applied the refresh phase
rotation lab/cas: the finish waits for 2 guards:
  podsTrustCA (pods-trust-ca on cp1): DENIED NEEDS_RESTART "restart the pods that started before every node accepted the new Kubernetes CA; they may trust the old one alone and lose the API server at the finish (1 pod): default/report-7c9f5d-x2lq"
  outputs: 1 output derived from ca was issued by the old value, which the finish stops trusting; refresh it:
    chalkctl run k8s kubeconfig --cluster lab --user admin --validity 8h --kubeconfig /home/op/lab/admin.kubeconfig --overwrite --secrets lab.json
chalkctl rotate lab/cas --resume finishes the rotation once they pass; --finish-now finishes it now.
```

Run the commands the `outputs` guard prints, and restart the pods `podsTrustCA` names, for example
with `kubectl rollout restart` on their Deployment. Then finish:

```sh
chalkctl rotate lab/cas --resume --secrets=lab.json
```

After the finish, chalkctl lists the kubeconfigs again: each still trusts the old CA besides the
new one, so run the commands once more.
[Keep kubeconfigs current through a rotation](kubeconfig.md#keep-kubeconfigs-current-through-a-rotation)
covers the recorded kubeconfigs and those chalkctl does not record.

After a leak of the Kubernetes CA's key, run the whole rotation in one command with
`--finish-now`. It passes both guards without waiting: the kubeconfigs it lists stop working at
the finish, and the pods that `podsTrustCA` names may lose the API server until they restart.

## Rotate the service-account key

The API server signs service-account tokens with this key. In the refresh, a control plane restarts
the workloads of the add-ons and the `Addon` documents, which get tokens of the new key at once.
The finish waits for two guards:

| Guard | Holds while | What passes it |
| --- | --- | --- |
| `finishAfter` | The cluster's longest token lifetime has not passed since the switch: `serviceAccount.maxTokenExpirationSeconds` of the `Cluster` document, one hour by default. It covers tokens held outside pods, such as those of `kubectl create token`. | Time. |
| `tokensCurrent` | A pod that started before the switch may still hold a projected token of the old key, which its kubelet renews once the token is older than 80% of its lifetime or than 24 hours; or a Secret of type `kubernetes.io/service-account-token`, created before the switch, holds a token of the old key, which nothing signs again. It expects to pass within two hours. | Time, for the pods: it answers RETRY until the last renewal. Deleting and recreating the Secrets it names, which it answers DENIED for. |

The `finishAfter` guard is longer than `--timeout`, so the command stops at the guards. The
rotation of the e2e test, on a cluster of one control plane, reads as follows, with its file
paths shortened:

```console
$ chalkctl rotate lab/serviceAccountKey --secrets=lab.json
lab.json records rotation lab/serviceAccountKey; …
lab/serviceAccountKey: the accept phase
  cp1: gate components-current on cp1: RETRY "its control plane: kube-apiserver is not Ready"
  cp1: gate components-current on cp1: OK "its components are current"
  cp1 applied the accept phase
lab/serviceAccountKey: every node applied the accept phase
lab/serviceAccountKey: the switch phase
  cp1: gate components-current on cp1: RETRY "its control plane: kube-apiserver is not Ready"
  cp1: gate components-current on cp1: OK "its components are current"
  cp1 applied the switch phase
lab/serviceAccountKey: every node applied the switch phase
lab/serviceAccountKey: the refresh phase
  cp1: gate components-current on cp1: OK "its components are current"
  cp1 applied the refresh phase
  refresh restart-addons on cp1: OK "restarted 3 workloads"
lab/serviceAccountKey: every node applied the refresh phase
rotation lab/serviceAccountKey: the finish waits for 2 guards:
  finishAfter: …
  tokensCurrent (tokens-current on cp1): RETRY "2 pods may hold projected tokens of the old key until …, when their kubelets renew them"
chalkctl rotate lab/serviceAccountKey --resume finishes the rotation once they pass; --finish-now finishes it now.
```

The RETRY lines of the gate are the control plane's API server restarting on its new files. Once
the token lifetime has passed, finish:

```sh
chalkctl rotate lab/serviceAccountKey --resume --secrets=lab.json
```

`--finish-now` finishes at once and refuses the tokens not renewed yet, as the e2e test does.

A longer token lifetime makes the wait longer. Lowering the lifetime does not shorten the tokens
already issued: lower it at least the old lifetime before the rotation's switch, or wait the old
lifetime after the switch before you finish.

## Rotate the encryption key

The API server encrypts Secrets in etcd with this key, named `chalkos-<time>` after the time it was
generated:

```sh
chalkctl rotate lab/encryptionKey --secrets=lab.json
```

In the refresh, a control plane rewrites every encrypted object, so the API server stores it under
the new key, and then counts the objects etcd holds under another key. While any remain, the step
answers RETRY with `rewrote <n> objects; etcd still holds <m> objects encrypted with another key
than <key>` and runs again; once none do, it answers `rewrote <n> objects, every one encrypted with
<key>`. The rewrite writes back unchanged the objects it rewrote already, so running it again does
no harm.

The finish waits for the guard `encryptedCurrent`: a control plane checks once more that etcd holds
no object under another key than the new one, because removing the old key would lose such
objects. While some remain, such as objects a control plane wrote before it ran on its new files,
the guard answers RETRY with `etcd holds <n> objects encrypted with another key than <key>, which
removing the old key would lose`, and the rotation rewrites the objects again. The command keeps
waiting while the guard answers RETRY, up to `--timeout`, and finishes once it passes.
`--finish-now` does not pass this guard.

On a large cluster the rewrite can take longer than `--timeout`, 10 minutes by default. Run the
command again with `--resume` and a longer `--timeout`.

## Revoke Kubernetes access

Neither chalkd nor the API server checks a revocation list for kubeconfigs or tokens. Access ends
when what the certificate or token chains to is no longer trusted:

- To revoke a kubeconfig, rotate the Kubernetes CAs and issue new kubeconfigs to everyone else. A
  short `--validity` on `chalkctl k8s kubeconfig`, 8 hours by default, limits how long a
  kubeconfig works without a rotation.
- To revoke a service-account token, delete its ServiceAccount or Secret in Kubernetes. To
  invalidate every token at once, rotate the service-account key.

A node's own access ends with its name: [`chalkctl node remove`](https://chalkos.dev/reference/cli/chalkctl_node_remove/)
retires it, and the cluster's admission policy refuses the kubelet of a retired name, as
[Troubleshoot Kubernetes](troubleshooting.md#a-nodes-writes-are-denied-as-retired) describes.

## Plan for certificate expiry

The four CAs live ten years, and a worker's kubelet client certificate a year, which the kubelet
renews itself. `chalkctl status` lists each material and certificate a node holds under
`certificates:` with its expiry, as in the e2e test's control plane:

```text
certificates:
  node                       expires 2027-12-07
  cluster CA                 expires 2126-01-01
  material ca                expires 2036-12-04
  material etcdCA            expires 2036-12-04
  material frontProxyCA      expires 2036-12-04
  material kubeletServingCA  expires 2036-12-04
  material nodeIssuer        expires 2126-01-01
  apiserver                  expires 2027-12-07
  apiserver-etcd-client      expires 2027-12-07
  apiserver-kubelet-client   expires 2027-12-07
  etcd-peer                  expires 2027-12-07
  etcd-server                expires 2027-12-07
  front-proxy-client         expires 2027-12-07
```

`k8s-agent.service` renews the control plane's own certificates, from `apiserver` to
`front-proxy-client`. Rotate the CAs before they expire.
[Rotations](https://chalkos.dev/operate/rotations/) covers the cluster CA, the
node issuer and node certificates.

## Check that it worked

The finish ends with `rotation lab/<target> is finished: every holder has the new value only`.
Then check that a new kubeconfig reaches the API server:

```sh
kubectl --kubeconfig=admin.kubeconfig get nodes
```

`chalkctl runs outputs --cluster lab --secrets=lab.json` shows each recorded kubeconfig as current.

## If something goes wrong

- A phase stopped at a node that did not confirm it within `--timeout`, or could not be reached:
  fix the node and run `chalkctl rotate lab/<target> --resume`. A phase applied again redoes
  nothing that is done.
- `its control plane: kube-apiserver is not Ready` for longer than a restart takes: the control
  plane's API server does not start on its new files. `chalkctl logs cp1 --unit kubelet.service`
  and `chalkctl status cp1` show why. `its control plane: etcd runs on files the node replaced`
  means that the kubelet has not restarted that static pod yet, and the same commands show why.
- `components-current` answers RETRY with `the add-ons' restart with the current Kubernetes CAs is
  not over`: it names the add-ons that did not restart and, as `<namespace>/Pod/<name>`, their pods
  from before the restart that still run. `kubectl get pods -A -l chalkos.dev/replace` lists these
  pods too. Continue with `--resume`, which waits for an add-on whose pods are still being replaced
  and restarts the others again.
- One of these pods stays, because the new pod of its add-on does not become Ready: fix the add-on
  and run `--resume`. To go on without it, wait until the `chalkctl` command has ended, delete the
  named pod and then run `--resume`. While the command runs, deleting the pod does not help, because
  the next attempt waits for the pod that took its place. The accept, the switch and the finish each
  restart the add-ons, so the rotation stops at this add-on again in the next of these phases.
- In the rotation of the service-account key, `restart-addons` does not end within its ten minutes:
  an add-on does not roll out. `kubectl get pods -A -l chalkos.dev/replace` lists the old pods that
  still run. If the rollout only takes longer, run `--resume`. If the add-on's new pod does not
  become Ready, fix the add-on before that, or remove it from its `Addon` document and delete it
  with kubectl. Deleting an old pod does not help in this rotation, because `--resume` then waits
  for the pod that took its place.
- `restart-addons` answers RETRY with `delete these pods, which may hold old CAs or tokens and which
  no add-on replaces any more`: the Deployment, DaemonSet or StatefulSet of an add-on was deleted
  during the restart, and its pods run on. Delete the pods it names. The rotation then goes on. If
  the command has ended, run `--resume`.
- The service-account key's finish waits at `finishAfter`: the cluster's token lifetime has not
  passed since the switch. Wait and run `--resume`, or pass `--finish-now` knowing that tokens not
  renewed yet are refused.
- `tokensCurrent` answers DENIED and names Secrets: delete and recreate them, then run `--resume`.
- `etcd holds <n> objects encrypted with another key than <key>, ...`: check with
  `chalkctl status` that etcd and every control plane are healthy, then run the same command
  again.
- A workload that talks to the API server fails with `certificate signed by unknown authority`
  after the finish: it started before the new CA was accepted and trusts the old CA alone, and
  `--finish-now` passed `podsTrustCA`. Restart it.

## What next

- [Rotations](https://chalkos.dev/operate/rotations/) rotates the cluster CA and
  the node issuer.
- [Upgrade Kubernetes](upgrade-kubernetes.md) rolls a new release through the cluster.
- [Certificates](../how-it-works/certificates.md) explains what each Kubernetes CA issues and how
  a rotation runs.
- [chalkctl rotate](https://chalkos.dev/reference/cli/chalkctl_rotate/) lists every flag.
