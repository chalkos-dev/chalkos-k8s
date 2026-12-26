---
title: "Get kubeconfigs"
description: "Write admin kubeconfigs with chalkctl k8s kubeconfig, give people their own, keep them current through a rotation of the Kubernetes CAs, and get one from the chalkos controller"
---

# Get kubeconfigs

This page is for an operator whose cluster runs and who needs access to its Kubernetes API. The
operation `chalkctl k8s kubeconfig` writes a kubeconfig with a client certificate that chalkctl
issues from the cluster's Kubernetes CA in the secrets file. No node takes part, so it works as
soon as the cluster's endpoint answers. The examples use the cluster `lab` and its secrets file
`lab.json`.

## Write an admin kubeconfig

```console
$ chalkctl k8s kubeconfig --cluster lab --user e2e --validity 1h --secrets=lab.json
issue   credential from lab/ca, CN=e2e O=chalkos:cluster-admins, 1h OK  sha256:3cb375f381ff… (credential, redacted)
render  kubeconfig                                          OK
wrote kubeconfig (mode 0600)
recorded in runs/lab.outputs.json: derives from ca, issued by sha256:c07a9f1342be
```

The trail names the certificate by its SHA-256 and never prints the key. The defaults write
`./kubeconfig` for the user `admin`, valid for eight hours. The file holds the certificate's
private key and is written with mode 0600. chalkctl leaves an existing file as it is unless
`--overwrite` is given. The flags:

| Flag | Default | Sets |
| --- | --- | --- |
| `--kubeconfig` | `kubeconfig` | The file to write; `-` writes to standard output. |
| `--validity` | `8h` | How long the certificate is valid. |
| `--user` | `admin` | The user name in the certificate, by which the API server and its RBAC know the holder. |
| `--cluster` | the only cluster of the flavor | The cluster of the cluster files. |

The kubeconfig names the cluster files' cluster as its cluster and `<user>@<cluster>` as its
context, so two clusters' kubeconfigs merge without clashing names. Its server is the URL of the
cluster's endpoint, and it trusts every certificate the nodes accept for the Kubernetes CA, so it
keeps working through a rotation of the CA. Write a new one from the secrets file when it expires.
[Operations](../reference/operations.md#kubeconfig) lists every flag of the operation.

Check it:

```sh
kubectl --kubeconfig kubeconfig get nodes
```

## Give someone access to the Kubernetes API

Issue each person a kubeconfig of their own, with their name and the shortest validity your routine
tolerates:

```sh
chalkctl k8s kubeconfig --user alice --validity 2160h --kubeconfig alice.kubeconfig --secrets=lab.json
```

Every kubeconfig of `chalkctl k8s kubeconfig` puts its holder in the group
`chalkos:cluster-admins`, which chalkos-k8s's add-ons bind to `cluster-admin`, so each one grants
full access to the cluster. RBAC can remove that binding, which it cannot do for the built-in
`system:masters`.

Nothing revokes a single kubeconfig. It works until its certificate expires or the Kubernetes CA is
rotated. [Revoke Kubernetes access](rotate-kubernetes-cas.md#revoke-kubernetes-access) takes access
away from everyone at once, so a short `--validity` lets a kubeconfig lapse without a rotation.

Narrower access uses Kubernetes RBAC. The API server accepts only client certificates and
service-account tokens, as
[Configure Kubernetes](configure.md#choose-how-clients-authenticate-to-the-api-server) explains. A
cluster admin can issue a client certificate for a user and group of their choice through the
Kubernetes
[certificate signing request API](https://kubernetes.io/docs/reference/access-authn-authz/certificate-signing-requests/#normal-user),
and bind that user or group to a narrower role.

## Keep kubeconfigs current through a rotation

The operation declares that its output derives from the Kubernetes CA, the material `ca`. When it
writes the kubeconfig to a file, chalkctl records the run in `runs/<cluster>.outputs.json` beside
the run record: the file's path, the arguments, and the fingerprints of the CA that issued it and
of those it trusts. A kubeconfig written to standard output, or copied elsewhere, is not recorded.

A rotation of the Kubernetes CAs makes each recorded kubeconfig stale. Its finish waits for the
guard `outputs` until each is written again, and prints the command that does it, the same
operation with the same arguments and `--overwrite`:

```text
lab/cas: 1 output derives from ca, which issues from its new value now; refresh it before the finish:
  chalkctl run k8s kubeconfig --cluster lab --user admin --validity 8h --kubeconfig /home/op/lab/admin.kubeconfig --overwrite --secrets lab.json
```

After the finish, chalkctl lists the kubeconfigs again: each still trusts the old CA besides the
new one. Run the commands once more to drop it. Until then, whoever holds the old CA's key could
pose as the API server to them. Issue the kubeconfigs that were not recorded again after the
finish. [Rotate the Kubernetes CAs](rotate-kubernetes-cas.md#rotate-the-kubernetes-cas) shows the
whole rotation.

`chalkctl runs outputs` lists the recorded kubeconfigs and whether each is current, and
`chalkctl runs forget` drops one you no longer use. A kubeconfig that expired, or whose file is
gone, no longer holds a rotation up:

```sh
chalkctl runs outputs --cluster lab --secrets=lab.json
chalkctl runs forget --cluster lab /home/op/lab/alice.kubeconfig
```

## Get a kubeconfig from the chalkos controller

A cluster that the [chalkos controller](https://controller.chalkos.dev/) runs has no secrets file
on a workstation. An `Operation` runs the same `kubeconfig` operation in the management cluster and
writes the kubeconfig into a Secret it owns:

```yaml title="kubeconfig.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: prod-kubeconfig, namespace: prod}
spec:
  clusterRef: {name: prod}
  run:
    operation: k8s/kubeconfig
    args: {user: admin, validity: 8h}
    outputs:
      kubeconfig: {secret: {name: prod-kubeconfig}}
```

Apply it, wait for it, and read the kubeconfig out of the Secret into a file only you can read:

```sh
kubectl apply -f kubeconfig.yaml
kubectl wait cop/prod-kubeconfig -n prod --for=jsonpath='{.status.phase}'=Succeeded --timeout=5m
(umask 077; kubectl get secret prod-kubeconfig -n prod -o jsonpath='{.data.kubeconfig}' | base64 -d > prod.kubeconfig)
```

A new kubeconfig needs a new Operation, or the same one deleted and applied again.
[Operations](https://controller.chalkos.dev/operations/) describes who may run which operation and
what a stale output is.

## What next

- [Rotate the Kubernetes CAs and keys](rotate-kubernetes-cas.md) replaces what the kubeconfigs
  chain to.
- [Certificates](../how-it-works/certificates.md#admin-kubeconfigs-carry-the-group-chalkoscluster-admins)
  explains the group the kubeconfigs carry.
