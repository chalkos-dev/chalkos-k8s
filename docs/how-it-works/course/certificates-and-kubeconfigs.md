---
title: "Certificates and kubeconfigs"
description: "Chapter 4 of the course: the Kubernetes CAs and keys, which node holds which, and what each node issues"
---

# Certificates and kubeconfigs

Chapter 4 of [the course](../index.md#the-course). It takes about 50 minutes: 25 for
this page and 25 for its readings. The homework is optional.

## The problem

A Kubernetes cluster runs on more keys than a chalkos node does. The API server, etcd, the
kubelets and the front proxy each prove who they are with a certificate. Service-account tokens
need a signing key, and the Secrets in etcd need an encryption key.

Nobody logs in to a chalkos node to create, copy or renew any of them. So the keys must come from
a place the operator already protects, and each node must hold no more than its type needs. No
certificate may wait for a person to renew it. A node that leaves must lose its access, although
the API server reads no revocation list.

[The node API](https://chalkos.dev/how-it-works/course/the-node-api/), a chapter of the chalkos
course, solves this for chalkd's own API with the cluster CA and the node issuer. This chapter
covers the Kubernetes side, which the flavor builds from managed materials.

## The picture

Five ideas carry the mechanism:

- The image declares four CAs and two keys as managed materials. `chalkctl secrets sync` generates
  them into the secrets file, beside the cluster CA and the node issuer. CAs that grant different
  access never share a key.
- The image also declares who gets what, in two shares. A control plane holds every material with
  its key. A worker holds two CA certificates and one leaf, its kubelet's client certificate.
- A node that holds a CA's key issues its own certificates. A control plane does so at every
  boot, into a directory in memory, and its agent renews the set long before it expires.
- A kubelet renews its client and serving certificates through the API server. An admin
  kubeconfig is issued on the workstation for a few hours, and RBAC gives it its rights.
- A retired node name reaches the API server as an admission policy, which denies every write of
  that node.

Choose a CA or a key to see what comes from it, or the materials of a node to see what the node
holds.

<figure class="course-figure" id="fig-materials">
--8<-- "docs/how-it-works/course/figures/certs-materials.svg"
<figcaption>The Kubernetes CAs and keys in the secrets file, the share each node type receives, and what a node issues from its share.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-materials" markdown>

Kubernetes CA { data-part="ca" data-lit="secrets f-cp f-w cp-mat admin l-apiserver l-kubeconfigs agent cp-kubelet w-ca w-leaf w-kubelet" }
:   The material `ca`, with the common name `kubernetes`. It issues the API server's serving
    certificate and every client certificate that the API server accepts: those in the
    kubeconfigs of the controller-manager and the scheduler, the agent's, every kubelet's and
    every admin's. It also issues the API server's client of the kubelets. Kubeconfigs and pods
    trust this CA alone. Its key is in the secrets file and on every control plane, where the
    controller-manager signs the kubelets' renewals with it.

Front-proxy CA { data-part="front-proxy" data-lit="secrets f-cp cp-mat l-frontproxy" }
:   The material `frontProxyCA`. It issues one certificate on each control plane,
    `front-proxy-client.crt`. The API server presents it when it passes a request on to an
    aggregated API server, and names the request's user in headers. Such a server believes the
    headers of a caller with this certificate, so whoever can issue one acts as any user there.
    A control plane uses the CA's key at boot and at a renewal alone, and `/run/k8s/pki` holds
    the CA's certificate without it.

etcd CA { data-part="etcd" data-lit="secrets f-cp cp-mat l-etcd agent" }
:   The material `etcdCA`. It issues the server and peer certificates of the node's etcd member,
    the API server's client of etcd and the agent's own etcd client. etcd trusts this CA alone,
    and a client it trusts may read and write everything. A certificate of the Kubernetes CA,
    such as a kubelet's or an admin's, opens no connection to etcd. This key stays out of
    `/run/k8s/pki` too.

Kubelet serving CA { data-part="serving" data-lit="secrets f-cp f-w cp-mat cp-kubelet w-serving w-kubelet" }
:   The material `kubeletServingCA`. The controller-manager signs every kubelet's serving
    certificate with it, and the API server verifies a kubelet against this CA alone when it
    fetches logs or runs `kubectl exec`. No kubeconfig and no pod trusts it. A serving
    certificate, even one approved by mistake, therefore never passes as the API server.

Service-account key { data-part="sa" data-lit="secrets f-cp cp-mat l-sa" }
:   The material `serviceAccountKey`, an ECDSA key on P-256. The API server and the
    controller-manager sign service-account tokens with `sa.key`. `sa.pub` holds every public key
    the API server accepts a token of, which is more than one during a rotation. A worker never
    sees the key.

Encryption key { data-part="enc" data-lit="secrets f-cp cp-mat l-enc" }
:   The material `encryptionKey`: 32 bytes under a name of the form `chalkos-<time>`. The
    preparation writes it into `encryption.json`, with which the API server encrypts Secrets in
    etcd with secretbox. A copy of etcd's data without this key shows no Secret.

A control plane's materials { data-part="cp-mat" data-lit="f-cp ca front-proxy etcd serving sa enc pki agent cp-kubelet" }
:   The share of the descriptor's coordinator role: all six materials with their keys, and the
    cluster's node issuer. chalkd keeps them on STATE and grants the six to `k8s-prepare`,
    `k8s-agent` and `k8s-vip` as systemd credentials, such as `material_ca.key.pem`. The node
    issuer stays with chalkd, which renews the node's own certificate with it. A worker's chalkd
    renews through the chalkd of a control plane at the cluster's endpoint, which the image names
    in `chalkos.nodeCertificate.renewVia`. Whoever takes over a control plane holds the cluster's
    Kubernetes.

The files a control plane issues { data-part="pki" data-lit="cp-mat l-apiserver l-kubeconfigs l-frontproxy l-etcd l-sa l-enc" }
:   `/run/k8s/pki`, which the static pods mount as `/etc/kubernetes/pki`. It holds six leaf
    certificates with their keys, two kubeconfigs, the certificates of the four CAs, the
    service-account keys and two configuration files of the API server. Of the four CA keys it
    holds two, `ca.key` and `kubelet-serving-ca.key`, because the controller-manager signs with
    them. Every leaf is valid for one year.

A worker's materials { data-part="w-mat" data-lit="f-w ca serving w-ca w-serving w-leaf w-kubelet" }
:   The share of every other node: the certificates of the Kubernetes CA and the kubelet serving
    CA without their keys, and the leaf `kubeletClient`. chalkctl issues that leaf from the
    Kubernetes CA each time it delivers the worker's materials, for the user `system:node:<node>`
    in the group `system:nodes`, valid for one year. A worker issues nothing. The preparation
    refuses a share with a key in it:
    `a worker holds no CA key, service account key or encryption key`.

A kubelet's certificates { data-part="w-kubelet" data-lit="cp-kubelet w-leaf ca serving" }
:   Two certificates in `/var/lib/kubelet/pki`, on VAR. The client certificate starts as the
    worker's leaf, or as the one a control plane issues for itself at boot. The kubelet renews it
    through a certificate signing request, which the controller-manager approves for a node that
    asks for its own name. The serving certificate starts as a request too. The agent on a
    control plane approves it when the node asks for its own name and addresses, and for nothing
    that stands for the cluster or another node.

Admin kubeconfig { data-part="admin" data-lit="ca secrets" }
:   What `chalkctl k8s kubeconfig` writes, with mode 0600. chalkctl issues the client certificate
    itself, from the Kubernetes CA in the secrets file, for the user `--user`, `admin` by default.
    It is valid for `--validity`, 8 hours by default. Its group is `chalkos:cluster-admins`, which
    the agent binds to `cluster-admin`. RBAC can take that binding away, which it cannot do for
    `system:masters`. Nothing revokes one kubeconfig, so a short validity is its only limit.

</div>

The image states the worker's leaf and the two shares in a few lines. The role `coordinator` is
the descriptor's name for the control planes:

```nix title="modules/k8s/secrets.nix"
--8<-- "modules/k8s/secrets.nix:shares"
```

### A control plane's certificates, from a boot to their renewal

The bootstrapped control plane `cp1` reboots. Step through what happens to its certificates.
Before each step, ask which key signs next and where that key is.

<figure class="course-figure" id="fig-boot">
--8<-- "docs/how-it-works/course/figures/certs-boot.svg"
<figcaption>The units that read a control plane's materials, and the directory in memory that they fill.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-boot" markdown>

1. `cp1` boots. `/run` is a tmpfs, so no certificate of the last boot is left. STATE still holds
   the materials that `chalkctl config apply` delivered: every CA with its key.
   { data-lit="mat pki" }
2. `k8s-prepare` starts before the kubelet. It locks the directory, so that no renewal writes at
   the same time, and reads the materials as credentials. Then it checks the share: a control
   plane's holds every CA with its key and no kubelet certificate, and no two of its CAs share a
   key.
   { data-lit="mat f-grant" data-text="prepare-note='takes the lock, checks the share'" }
3. It issues six leaf certificates and the client certificates of two kubeconfigs, each with a
   new key and valid for one year. It writes them into a new directory, with the CA certificates,
   the two CA keys that the controller-manager signs with, the service-account keys and the
   encryption configuration. Then it moves that directory into place in one step.
   { data-lit="prepare f-issue" data-set="pki=written" data-text="prepare-note='issues from the CAs' pki-note='a new set, valid for one year'" }
4. It issues a client certificate for the node's own kubelet, puts it into the kubelet's store on
   VAR and writes the kubelet's kubeconfig last. The kubelet starts once that file exists.
   { data-lit="prepare f-kubelet" data-set="kubelet=active" data-text="kubelet-note='runs as system:node:cp1'" }
5. The preparation renders the static pods, and the kubelet starts them. They mount the
   directory read-only. Each pod carries a hash of the files it mounts in the annotation
   `chalkos.dev/certificates`.
   { data-lit="kubelet f-mount" data-set="pki=active pods=active" data-text="pods-note='mount the directory read-only'" }
6. `k8s-agent` starts after the preparation. For its own calls it issues itself two client
   certificates, one from the Kubernetes CA and one from the etcd CA. They live one hour, exist
   in memory alone and are replaced at half their lifetime. The API server client is
   `chalkos:chalkd` in `system:masters`, because the agent creates the RBAC bindings that
   everything else depends on.
   { data-lit="mat" data-set="agent=active" data-text="agent-note='two clients in memory, one hour'" }
7. Eight months pass without a reboot. Two thirds of the lifetime of the certificate that expires
   first are over, so the agent renews the whole set. In a cluster of three or more control planes
   it first checks that etcd keeps its quorum without this member, and reserves the restart. It
   then writes a new set and exchanges the two directories. The previous set stays in
   `/run/k8s/pki.old`, because a running container keeps the directory it mounted.
   { data-lit="mat f-renew" data-set="pki=written pki-old=inactive f-old=inactive" data-text="agent-note='renews at two thirds of a year' pki-note='the renewed set' old-note='still mounted by the running pods'" }
8. The agent renders the static pods again. The hash in the annotation differs, so the kubelet
   starts each pod again on the new files. A reboot before the eight months are over starts at
   step 1 instead.
   { data-lit="agent kubelet f-mount" data-set="pki=active pods=active f-old=absent" data-text="pods-note='started again on the new set' old-note='kept until the next renewal'" }

</div>

The table of leaves in `controlPlaneFiles`, which `ControlPlane` calls, is the whole policy of steps
3 and 7: a file, its key, the CA that signs and the identity.

```go title="pkg/kubernetes/pki/controlplane.go"
--8<-- "pkg/kubernetes/pki/controlplane.go:leaves"
```

The set is thus replaced at every boot, and after eight months without one, and no operator
takes part. A delivery prepares the node again too, but that preparation keeps a set that still
fits, which `CheckControlPlane` checks with the same table. A delivery that changes a name in the
certificates, one of the four CAs or one of the two keys replaces the whole set.
[Upgrades behind quorum](upgrades-behind-quorum.md), chapter 6, covers the quorum check and the
reservation. A worker has no such sequence. Its preparation installs the delivered leaf, unless
the kubelet's store holds a certificate that the kubelet renewed, that still verifies and that
expires later.

### A node that leaves

Revocation is chalkos's mechanism: chalkd on every node refuses a certificate by its name, as
[Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/) of the
chalkos course teaches. The API server reads neither of chalkos's lists. It accepts a kubelet's
client certificate until the certificate expires, and the kubelet may renew it. The flavor closes
this gap for a retired name alone, through the descriptor's `revoke` phase:

- A cutoff leaves the name usable, so a node reinstalled under it registers again. The phase
  does nothing for a cutoff.
- A retired name is never issued again. The hook `revoke` runs on another control plane, whose agent
  adds the name to the ConfigMap `kube-system/chalkos-revoked-nodes`, applies the admission policy
  `chalkos-revoked-nodes` and deletes the name's Node.

The policy denies every write of a user `system:node:<name>` whose name is in the list, with a
message such as `node w1 is retired`. Such a kubelet can neither register again nor request a
certificate. Its reads still pass, because admission sees writes alone.

### What a rotation replaces

`chalkctl rotate` replaces these materials while the cluster runs. It has three Kubernetes
targets: the four CAs together, the service-account key and the encryption key.
[A rotation replaces the Kubernetes CAs and keys](../certificates.md#a-rotation-replaces-the-kubernetes-cas-and-keys)
describes how each one runs.

## Read

Read these sections in this order. They take about 25 minutes. Each one comes with something to
look for.

1. [The CAs and keys of a cluster come from the secrets file](../certificates.md#the-cas-and-keys-of-a-cluster-come-from-the-secrets-file),
   2 minutes. Look for the two CAs that must not be the Kubernetes CA, and for what each
   mix-up would allow.
2. [Each node holds the materials of its type](../certificates.md#each-node-holds-the-materials-of-its-type),
   2 minutes. Look for the two credential files that exist only while a rotation runs.
3. [The flags follow kubeadm with a few access choices](../control-plane.md#the-flags-follow-kubeadm-with-a-few-access-choices),
   3 minutes. Look for the protected flags that name a file of this chapter.
4. [A control plane issues its certificates at every boot](../certificates.md#a-control-plane-issues-its-certificates-at-every-boot),
   5 minutes. Look for the two cases in which a renewal does not wait for etcd's quorum.
5. [Node certificates renew within the cluster](../certificates.md#node-certificates-renew-within-the-cluster),
   1 minute. Look for which of chalkos's three ways to renew a worker uses.
6. [Kubelets renew their own certificates](../certificates.md#kubelets-renew-their-own-certificates),
   3 minutes. Look for what the approver's check proves, and for what it does not prove.
7. [Admin kubeconfigs carry the group chalkos:cluster-admins](../certificates.md#admin-kubeconfigs-carry-the-group-chalkoscluster-admins),
   1 minute. Look for what the operation declares, and for who reads that declaration.
8. [Revocation reaches Kubernetes through retired names](../certificates.md#revocation-reaches-kubernetes-through-retired-names)
   with its three subsections, 5 minutes. Look for the two places where the list takes effect,
   and for what a retired kubelet can still read.
9. [Limits](../certificates.md#limits), 1 minute. Look for the limit that a short validity
   answers.

## In the code

The Nix modules declare the materials and who may read them. The Go packages read a share, issue
from it and keep the result current:

| Mechanism | Code |
| --- | --- |
| The materials, the worker's leaf and the two shares | `modules/k8s/secrets.nix` |
| The units that may read the materials | `modules/k8s/node.nix`, `modules/k8s/agent.nix` |
| A node's share as a unit reads it, and its checks | `pkg/kubernetes/pki/secrets.go`, `pkg/kubernetes/k8ssecrets` |
| The files of a control plane | `ControlPlane` and `CheckControlPlane` in `pkg/kubernetes/pki/controlplane.go` |
| The preparation and the kubelet's store | `pkg/kubernetes/node/prepare.go`, `kubelet.go` |
| The lock, the exchange of the directories and the renewal | `pkg/kubernetes/node/certificates.go`, `pkg/agent/controlplane.go` |
| The agent's clients in memory | `pkg/agent/credential.go` |
| The flag that names each file | `pkg/kubernetes/manifests/manifests.go` |
| The approver of kubelet serving certificates | `pkg/kubernetes/apply/approver.go` |
| The admin kubeconfig | `kubeconfig` in `modules/k8s/operations.nix`, `modules/k8s/kubeconfig.tmpl` |
| The RBAC bindings of the groups | `pkg/kubernetes/addons/addons.go` |
| Retired names: the hook, the list and the policy | `pkg/hooks/revoke.go`, `pkg/agent/revoke.go`, `pkg/kubernetes/revoked` |

## Check yourself

Answer each question before you open it.

??? question "A worker is taken over, and the attacker reads the kubelet's client certificate and key. etcd listens on a control plane's address. What can the attacker do there?"

    Nothing. etcd verifies its clients against the etcd CA alone, and the kubelet's certificate
    comes from the Kubernetes CA, so the TLS handshake fails. A worker's share holds no
    certificate of the etcd CA at all. With one CA for both, the same certificate would read and
    write all of etcd, past the API server's authorisation. This is why a node refuses a share
    whose CAs share a key.

??? question "A control plane has run for 300 days without a reboot. How old is its API server's certificate, and what did the cluster notice on the way?"

    About 57 days. The preparation issued the set at boot, and the agent renewed it after two
    thirds of a year, on day 243. The renewal started the node's static pods again, etcd
    included. Before that it checked that etcd keeps its quorum without this member, and it
    reserved the restart. Control planes that booted on the same day are due on the same day, and
    the reservation makes them take turns.

??? question "A worker's materials are 14 months old. Its VAR volume is reset, and the worker boots. Does its kubelet join the cluster again?"

    No. The certificate that the kubelet renewed lived in `/var/lib/kubelet/pki`, on VAR, and is
    gone. The preparation installs the leaf of the materials, which expired two months ago, and
    the API server refuses it. A worker holds no CA key, so it cannot issue another.
    `chalkctl config apply <node> --materials` delivers the materials again, with a new leaf. A
    control plane in the same state recovers alone, because it issues its kubelet's certificate
    at every boot.

??? question "An operator wrote a kubeconfig with --validity 720h yesterday and leaves the team today. What ends the access of that file?"

    Its expiry in 29 days, or a rotation of the cluster's CAs. The API server reads no revocation
    list, and nothing revokes one kubeconfig. RBAC sees the group `chalkos:cluster-admins` and
    not the file, so it cannot tell this kubeconfig from another admin's. The default of 8 hours
    exists for this case: a kubeconfig is written when it is needed, and the secrets file stays
    the credential that is guarded.

??? question "A worker is stolen from its rack. The operator runs chalkctl node revoke for its name without --retire. What does the machine still have?"

    Its kubelet's access. The cutoff makes chalkd on every node refuse the machine's node
    certificate, so no node API serves it. Its kubelet's client certificate still verifies at
    the API server, and the kubelet may renew it there for its own name as often as it likes.
    A cutoff fits a machine that is reinstalled under its name. A machine that may be in someone
    else's hands leaves under a retired name, with `chalkctl node remove` or
    `chalkctl node revoke --retire`. Then the admission policy denies each of its writes, and a
    renewal is a write.

## Homework

Each exercise stands alone and needs a checkout of chalkos-k8s and Nix, and no virtual machine.

### Observe: list what a control plane writes

About 20 minutes. The package's tests build a control plane's share from test keys. A test of
your own prints what `ControlPlane` makes of it. Save this as
`pkg/kubernetes/pki/course_test.go`:

```go
package pki

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/pki/pkitest"
)

// TestCourse prints the files a control plane writes to /run/k8s/pki.
func TestCourse(t *testing.T) {
	share := controlPlaneSecrets(t, secrets(t), pkitest.NodeIssuer(t, now))
	files, err := ControlPlane(share, testCluster(), testNode, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(name, ".crt") {
			t.Log(name)
			continue
		}
		cert, err := pki.ParseCertificate(files[name])
		if err != nil {
			t.Fatal(err)
		}
		until := cert.NotAfter.Format("2006-01-02")
		t.Logf("%s: %s, from %s, until %s", name, cert.Subject, cert.Issuer.CommonName, until)
	}
}
```

Write down, before you run it: how many files the directory holds, which of the four CA keys are
among them, which file names an identity in `system:masters`, and the issuer of
`apiserver-etcd-client.crt`. The tests' clock stands at 6 October 2026. Then run the test, and
delete the file afterwards:

```sh
nix develop --command go test ./pkg/kubernetes/pki -run TestCourse -v
```

??? success "What the directory holds"

    ```text
    === RUN   TestCourse
        course_test.go:30: apiserver-etcd-client.crt: CN=chalkos:kube-apiserver-etcd-client, from etcd-ca, until 2027-10-06
        course_test.go:22: apiserver-etcd-client.key
        course_test.go:30: apiserver-kubelet-client.crt: CN=chalkos:kube-apiserver-kubelet-client, from kubernetes, until 2027-10-06
        course_test.go:22: apiserver-kubelet-client.key
        course_test.go:30: apiserver.crt: CN=kube-apiserver, from kubernetes, until 2027-10-06
        course_test.go:22: apiserver.key
        course_test.go:22: authentication.json
        course_test.go:30: ca-signing.crt: CN=kubernetes, from kubernetes, until 2036-10-03
        course_test.go:30: ca.crt: CN=kubernetes, from kubernetes, until 2036-10-03
        course_test.go:22: ca.key
        course_test.go:22: controller-manager.kubeconfig
        course_test.go:22: encryption.json
        course_test.go:30: etcd/ca.crt: CN=etcd-ca, from etcd-ca, until 2036-10-03
        course_test.go:30: etcd/peer.crt: CN=cp1, from etcd-ca, until 2027-10-06
        course_test.go:22: etcd/peer.key
        course_test.go:30: etcd/server.crt: CN=cp1, from etcd-ca, until 2027-10-06
        course_test.go:22: etcd/server.key
        course_test.go:30: front-proxy-ca.crt: CN=front-proxy-ca, from front-proxy-ca, until 2036-10-03
        course_test.go:30: front-proxy-client.crt: CN=front-proxy-client, from front-proxy-ca, until 2027-10-06
        course_test.go:22: front-proxy-client.key
        course_test.go:30: kubelet-serving-ca-signing.crt: CN=kubelet-serving-ca, from kubelet-serving-ca, until 2036-10-03
        course_test.go:30: kubelet-serving-ca.crt: CN=kubelet-serving-ca, from kubelet-serving-ca, until 2036-10-03
        course_test.go:22: kubelet-serving-ca.key
        course_test.go:22: sa.key
        course_test.go:22: sa.pub
        course_test.go:22: scheduler.kubeconfig
    --- PASS: TestCourse (0.00s)
    PASS
    ok  	github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki	0.009s
    ```

    The directory holds 26 files. Two CA keys are among them, `ca.key` and
    `kubelet-serving-ca.key`, for the two signers of the controller-manager. The keys of the etcd
    CA and the front-proxy CA sign in `k8s-prepare` and in the agent alone, so they stay in the
    credentials. No file is in `system:masters`: the agent's client exists in memory alone. The
    API server's client of etcd comes from the etcd CA, like etcd's own certificates. Every leaf
    ends one year after the test's clock, and the test's CAs end in 2036.

### Read: follow a kubelet's certificate

About 30 minutes. Read `controlPlaneFiles` in `pkg/kubernetes/pki/controlplane.go`, `Validate` and
`VerifyKubeletClient` in `pkg/kubernetes/pki/secrets.go`, `installKubeletClient` and
`checkRenewedClient` in `pkg/kubernetes/node/kubelet.go`, and `Policy` in
`pkg/kubernetes/revoked/policy.go`. Answer:

1. `controlPlaneFiles` returns `ca.crt` and `ca-signing.crt`, both from the Kubernetes CA. Why two
   files?
2. `VerifyKubeletClient` refuses a kubelet certificate whose groups are not `system:nodes` alone.
   The Kubernetes CA signed the certificate. What does the check add?
3. `Validate` verifies a worker's kubelet certificate at the time `cert.NotBefore`, not at the
   current time. What does that let through, and which check still uses the current time?
4. `checkRenewedClient` keeps the kubelet's own certificate only if it expires after the one
   passed in. On which node type does the kubelet's own certificate lose, and when not?
5. `Policy` writes the retired names into the expression and takes no parameters. What would a
   policy with parameters do while a control plane starts?

??? success "Answers"

    1. `ca.crt` is `CABundle()`: every certificate of the Kubernetes CA that the node trusts,
       which is more than one during a rotation. The controller-manager's signers need the one
       certificate that belongs to `ca.key`, and that is `ca-signing.crt`. The kubelet serving CA
       has the same pair of files for the same reason.
    2. A limit on the materials themselves. A node authenticates as whatever its certificate
       says, and any group beside `system:nodes` gives a kubelet more than the node authoriser
       allows a node. The comment names the worst case, `system:masters`. `Validate` also
       compares the name with the node's own, so that no node runs its kubelet as another.
    3. An expired leaf. `Validate` checks what the materials are, not how old they are, so a
       worker with old materials still prepares. `checkRenewedClient` verifies the certificate
       in the kubelet's store at the current time, so an expired one there is replaced.
    4. On a control plane. Its preparation issues a certificate at every boot that is valid for
       one year from that moment. One that the kubelet renewed earlier ends earlier, as long as
       the controller-manager signs for no more than a year. An operator who raises
       `cluster-signing-duration` changes that.
    5. It would deny every request it matches, from any user, until its informer has read the
       parameters. With the names in the expression there is nothing to wait for. The failure
       policy is `Fail`: if the API server cannot evaluate the policy, it denies a node's write.

### Change: verify kubelets with the wrong CA

About 20 minutes. Many clusters have one CA for the API server and for the kubelets' serving
certificates. In `controlPlaneFiles`, the entry of `FileKubeletServingCA` is
`[]byte(s.KubeletServingCABundle())`. Replace the value with `[]byte(s.CABundle())`. List the
package's tests, predict which of them fail, and run them:

```sh
grep -h '^func Test' pkg/kubernetes/pki/*_test.go
nix develop --command go test ./pkg/kubernetes/pki
```

The exercise is done when you can say what each failing test protects. Undo the change
afterwards.

??? note "A hint"

    `kubelet-serving-ca.crt` is the file that the API server's flag
    `--kubelet-certificate-authority` names. The controller-manager still signs with the kubelet
    serving CA's key.

??? success "The three tests that fail"

    The hashes differ in every run, because the tests generate their keys:

    ```text
    --- FAIL: TestControlPlaneFilesHoldBundles (0.01s)
        bundles_test.go:165: accepting: kubelet-serving-ca.crt holds [854a69c84f215f26252ca5697f206f3e0ac6dfedf0b85beaa66921482bb4cc51 f8c7c8099fc873c8f385de8f86cb76bbff713b57078869dd2aecdec0149ea4ba]
        bundles_test.go:165: switched: kubelet-serving-ca.crt holds [f8c7c8099fc873c8f385de8f86cb76bbff713b57078869dd2aecdec0149ea4ba 854a69c84f215f26252ca5697f206f3e0ac6dfedf0b85beaa66921482bb4cc51]
    --- FAIL: TestControlPlaneCertificates (0.00s)
        controlplane_test.go:128: the kubelet serving CA files differ from the share
    --- FAIL: TestKubeletServingTrustedByTheAPIServerAlone (0.00s)
        controlplane_test.go:428: the API server's kubelet CA refuses the kubelet's serving certificate: x509: certificate signed by unknown authority
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki	0.091s
    FAIL
    ```

    The failure of `TestKubeletServingTrustedByTheAPIServerAlone` is the one a cluster would
    show: the API server would refuse every kubelet's serving certificate, and `kubectl logs` and
    `kubectl exec` would stop.
    `TestControlPlaneCertificates` compares each CA file with the share it came from.
    `TestControlPlaneFilesHoldBundles` checks the same during a rotation, when each file holds
    two certificates. To finish the change, the controller-manager would have to sign serving
    certificates with the Kubernetes CA. Then every client that trusts that CA would accept a
    kubelet's serving certificate for the names it carries, which is what the second half of
    `TestKubeletServingTrustedByTheAPIServerAlone` forbids.

## Next

[Addresses, the VIP and pod traffic](addresses-the-vip-and-pod-traffic.md), chapter 5, turns to
the network: the address a node picks, the virtual address of the API server, and the path
between pods on two nodes.

To go deeper:

- [The cluster registry and the air gap](the-cluster-registry-and-the-air-gap.md) is a deep dive
  on the one server of the flavor that checks chalkos's node certificates.
- [Get kubeconfigs](../../k8s/kubeconfig.md) shows the operation from the operator's side.
