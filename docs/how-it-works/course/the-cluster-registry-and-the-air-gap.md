---
title: "The cluster registry and the air gap"
description: "A deep dive of the course: how a node finds each image it pulls, how the control planes serve images to their own cluster, and how a cluster comes up without the internet"
---

# The cluster registry and the air gap

A deep dive of [the course](../index.md#the-course), to read after
[chapter 2](from-seven-kinds-to-a-running-kubelet.md). It takes about 35 minutes: 15 for this
page and 20 for its readings. The homework is optional.

## The problem

Chapter 2 ended with a running kubelet. The first thing a kubelet does is ask for an image. The
OS image holds the programs that run on the host and not one container image. etcd, the API
server, CoreDNS and every workload are container images, and by default containerd fetches them
from registries on the internet.

A cluster without that connection needs a registry of its own, and it needs one early. The
registry must serve the image of the API server before an API server exists, so it cannot be a
pod of the cluster it feeds. It also holds what every node runs, so the question of who may
write to it is a question about the whole cluster.

This page follows one pull from the kubelet to a layer on a disk, and then a whole cluster from
a USB disk to its first running pod.

## The picture

Six ideas carry the mechanism:

- A node runs two sorts of images. The OS image fixes containerd, the kubelet, the CNI plugins
  and the registry's program. The `Cluster` document names every other image by its digest, and
  containerd pulls those.
- containerd finds an image through one file for each registry host, a `hosts.toml`. It lists
  places to ask, in order: the cluster registry's endpoints, the endpoints of the host's
  `Mirror`, then the host itself. containerd reads the file at every pull.
- The cluster registry is a systemd unit, `k8s-registry.service`, on every control plane. It
  starts before the kubelet and depends on nothing in Kubernetes, so it serves the images of the
  control plane that runs beside it.
- The registry trusts what the node trusts. It serves the node certificate and checks every
  request against the cluster CAs and the lists that chalkd keeps in `/run/chalkos/node`. A
  certificate of the cluster CA reads. A client certificate of the admin role writes.
- Nothing fills the registry and nothing copies between its endpoints. An admin pushes each
  image to every endpoint.
- A password is the other way to a private image. A `Registry` document with a `username` and a
  `password` gives every pod on the node the images of its host, through the kubelet's
  credential provider. The cluster registry ignores such credentials.

### One pull through the mirrors

The cluster of this figure has the control planes `cp1` and `cp2` and the worker `w1`. Its
`ClusterRegistry` mirrors `registry.k8s.io` and names the endpoints `192.168.1.11` and
`192.168.1.12`. Step through one pull, and then through an endpoint that lacks the image.

<figure class="course-figure" id="fig-pull">
--8<-- "docs/how-it-works/course/figures/registry-pull.svg"
<figcaption>The places the worker w1 asks for an image of registry.k8s.io, and what the first one does with the request.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-pull" markdown>

1. On `w1`, the kubelet starts a pod of CoreDNS and asks containerd for
   `registry.k8s.io/coredns/coredns:v1.14.6`, at the digest that the `Cluster` document pins.
   { data-lit="kubelet f-ask containerd" data-text="kubelet-note='starts a pod of CoreDNS' ctr-note='is asked for the image'" }
2. containerd takes the host of the reference and reads
   `/run/containerd/certs.d/registry.k8s.io/hosts.toml`. `k8s-registry-mirrors.service` wrote
   the file from the node's `ClusterRegistry`, `Mirror` and `Registry` documents. `w1` serves no
   endpoint, so the endpoints stand in the order of the document. A node that serves one finds
   its own first.
   { data-lit="containerd hosts" data-text="ctr-note='reads the hosts file'" }
3. containerd connects to the first place, `https://192.168.1.11:5000/v2/registry.k8s.io`. The
   file sets `override_path`, which makes that path the root of the registry API. That is how
   one registry serves the images of many hosts. containerd verifies the node certificate of
   `cp1` by the cluster CAs in `/run/chalkos/node/cluster-ca.pem` and presents the node
   certificate of `w1`.
   { data-lit="containerd client f-cp1 registry" data-set="f-cp1=active" data-text="ctr-note='connects to cp1' reg-note='takes the certificate'" }
4. The registry asks for a certificate during the handshake and verifies nothing there. It
   checks each request instead. For this `GET` it reads the node's trust again and verifies the
   chain of the certificate against the cluster CAs. A request without a certificate, or with
   one that does not verify, gets 401. After a certificate that does not verify, the registry
   also closes the connection.
   { data-lit="registry f-check check" data-text="check-1='chain: verifies'" }
5. The registry then asks the revocation list and the retired names, as chalkd does. A
   certificate that they name gets 403. The role comes last. A read needs a certificate of the
   cluster CA and nothing more, so a node passes. A write needs a client certificate of the
   admin role, and a certificate of the node issuer is a node's, whatever it claims. The
   registry drops the `Authorization` header of a read.
   { data-lit="check" data-set="check=trusted" data-text="check-2='lists: not named' check-3='role: a node may read'" }
6. The registry serves the manifest and then the layers from `/var/lib/k8s-registry`, where the
   image lives below `registry.k8s.io/coredns/coredns`. The pod starts.
   { data-lit="f-serve store containerd kubelet" data-set="store=active" data-text="store-note='holds the image' ctr-note='unpacks the image' kubelet-note='the pod runs'" }
7. Suppose nobody pushed the image to `cp1`. The registry answers that it has no such manifest,
   and containerd goes on to the second place, `cp2`. It presents the same certificate, and
   `cp2` makes the same check. Nothing copies images between the endpoints, so `cp2` holds the
   image only if a push went to it.
   { data-lit="f-cp2 cp2" data-set="store=empty cp2=active f-cp2=active" data-text="store-note='lacks the image' cp2-note='holds the image' ctr-note='goes on to cp2'" }
8. With the image on no endpoint, containerd tries the endpoints of the host's `Mirror` and then
   `registry.k8s.io` itself. A cluster with a connection gets the image there, which hides a gap
   in the registry. In an air gap nothing answers, the pull fails, and the kubelet tries again
   later.
   { data-lit="f-cp1 f-cp2 f-mirror mirror f-up upstream" data-set="f-cp1=inactive f-cp2=inactive cp2=empty mirror=bad upstream=bad" data-text="cp2-note='lacks the image' mirror-note='none, or out of reach' up-note='out of reach' ctr-note='finds the image nowhere' kubelet-note='the pull fails'" }

</div>

The check runs at every request and never at the handshake alone. A certificate verified at the
handshake would stay good for as long as its client keeps the connection. Read per request, a
revocation or a rotation of the cluster CA holds from the next request on, without a restart.

### A cluster comes up in an air gap

An air gap removes places 3 and 4 of the hosts file. Everything a node would fetch then comes
in through a workstation, and the order matters: the registry must hold the images before the
first pod asks. The figure shows one control plane of three.

<figure class="course-figure" id="fig-airgap">
--8<-- "docs/how-it-works/course/figures/registry-airgap.svg"
<figcaption>What a connected machine prepares, what the workstation carries into the air gap, and what each part of a control plane starts from.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-airgap" markdown>

1. On a connected machine, the operator builds or pulls the OS image and the installer.
   `chalkbuild copy --refs refs.txt --to images/containers` collects the container images:
   every reference of the `images` block of the `Cluster` document and of the workloads, each by
   its digest. A reference without a digest fails.
   { data-lit="out-os out-ctr out-tools" }
2. Everything crosses the gap as files: the image directory, the OCI layout with `refs.txt`, the
   two programs and the cluster files. chalkctl reads the image directory without a network.
   { data-lit="f-carry ws-image ws-ctr" data-set="ws-image=written ws-ctr=written" data-text="ws-image-note='read without a network' ws-ctr-note='every image, by digest'" }
3. `chalkctl install` sends each node the image directory. The OS image brings every program
   that runs on the host, the registry's among them. It brings no container image.
   { data-lit="ws-image f-install os" data-set="os=active" data-text="os-note='and the registry: installed'" }
4. The config holds a `ClusterRegistry` whose endpoints name a static address of every control
   plane. On those nodes the output `k8s-registry` renders the port, and `k8s-registry.service`
   starts at the first boot, before the kubelet. Its storage is empty. The cluster is not
   brought up yet, because no image is there to pull.
   { data-lit="reg" data-set="reg=staged" data-text="reg-note='serves, and holds nothing'" }
5. The operator issues an admin client file with `chalkctl client new --role admin --ttl 8h`
   and pushes with `chalkbuild copy --from images/containers --refs refs.txt --client-file
   admin.json`, with one `--to` for each endpoint. Each endpoint makes the check of the first
   figure and finds the admin role. Each reference of `refs.txt` names a tag and a digest, and
   `chalkctl k8s registry-list` then shows every image once for every control plane.
   { data-lit="ws-ctr ws-admin f-push reg" data-set="ws-admin=trusted reg=active" data-text="admin-note='issued for 8 hours' reg-note='holds every image of refs.txt'" }
6. `chalkctl config apply` brings the cluster up. On each control plane the kubelet starts the
   static pods, and containerd pulls the sandbox image, etcd, the API server, the
   controller-manager and the scheduler from the node's own endpoint.
   { data-lit="reg f-pods pods" data-set="pods=active" data-text="pods-note='pulled from the node itself'" }
7. The agent applies kube-proxy, flannel and CoreDNS. Every node pulls their images from the
   registry: a control plane from itself first, a worker from the endpoints in their order.
   { data-lit="reg f-addons addons" data-set="addons=active" data-text="addons-note='kube-proxy, flannel, CoreDNS: running'" }
8. From here on the cluster takes no image from outside. A pod whose image is on a host outside
   `mirrors`, or was never pushed, fails to pull. A new image goes the way of steps 1, 2 and 5
   before a config names it.
   { data-lit="out-ctr ws-ctr addons" data-text="addons-note='an image not pushed fails to pull'" }

</div>

Images are one of four things a cluster takes from outside by default. The guide in the readings
covers the others: the OS image, chalkctl and the time.

## Read

Read these sections in this order. They take about 20 minutes. Each one comes with something to
look for.

1. [The image fixes the kubelet, the config names the other images](../overview.md#the-image-fixes-the-kubelet-the-config-names-the-other-images),
   2 minutes. Look for the images that the `Cluster` document names, and for what the image
   refuses about their versions.
2. [containerd pulls through the mirrors of the node](../overview.md#containerd-pulls-through-the-mirrors-of-the-node),
   2 minutes. Look for the three units that write what containerd and the kubelet read, and for
   how a new set of hosts files replaces the old one.
3. [The cluster registry serves images from the control planes](../overview.md#the-cluster-registry-serves-images-from-the-control-planes),
   5 minutes. Look for what a collection does to a push that runs at the same time, and for how
   the hooks of the three operations reach the registry.
4. [The cluster registry checks each request against the node's trust](../certificates.md#the-cluster-registry-checks-each-request-against-the-nodes-trust),
   3 minutes. Look for the two status codes of a refusal, and for the certificates to which the
   node's lists do not apply.
5. [Pods pull private images with node credentials](../overview.md#pods-pull-private-images-with-node-credentials),
   3 minutes. Look for who else receives the credentials of a registry, and for why a changed
   password restarts the kubelet.
6. [What comes in from outside](../../guides/air-gapped.md#what-comes-in-from-outside),
   [Cut the connection](../../guides/air-gapped.md#cut-the-connection) and
   [Limits](../../guides/air-gapped.md#limits), 3 minutes. Look for why a missing image goes
   unnoticed on a connected network.
7. [Point the nodes at the registry](../../k8s/cluster-registry.md#point-the-nodes-at-the-registry),
   2 minutes. Look for the documents that send chalkd to the cluster registry for an OS image,
   and for why the first install cannot use them.

## In the code

Two short functions hold the two decisions of this page. The first gives the order in which a
node asks the endpoints:

```go title="pkg/kubernetes/clusterregistry/registry.go"
--8<-- "pkg/kubernetes/clusterregistry/registry.go:ordered"
```

The second is the end of `Server.client`, the check of one request. Above it, the function reads
the node's trust and puts the cluster CAs into `roots`. A read that does not verify gets a second
try against the reader CAs, which a `ClusterRegistry` names for other clusters.

```go title="pkg/registry/registry.go"
--8<-- "pkg/registry/registry.go:check"
```

The module holds what is declared, and the Go packages hold what runs:

| Part | Where |
| --- | --- |
| The kind `ClusterRegistry`, the unit, its user, its hooks and operations | `modules/k8s/registry.nix` |
| The units that write containerd's hosts and the kubelet's credentials | `modules/k8s/registries.nix` |
| containerd's own config, and the sandbox image | `modules/k8s/containerd.nix` |
| The endpoints' order and URLs, and the firewall table | `pkg/kubernetes/clusterregistry/registry.go` |
| The hosts files, the client file and their swap | `RegistryMirrors` in `pkg/kubernetes/units/units.go` |
| The output `k8s-registry` | `pkg/kubernetes/render/registry.go` |
| The registry: the check, the socket and the collection | `pkg/registry/registry.go` |
| The program, its listeners and its readiness | `cmd/chalkos-k8s-registry/main.go` |
| The hooks of `registry-list`, `registry-delete` and `registry-gc` | `pkg/hooks/registry.go` |
| The kubelet's credential provider | `pkg/kubernetes/credprovider` |
| Who may read and write, as a test | `TestRegistry` in `pkg/registry/registry_test.go` |
| The registry on a booted node | `nix/checks/registry` |

## Check yourself

Answer each question before you open it.

??? question "cp1 reboots for an upgrade. On the worker w1, a new pod needs an image that is in the registry. What does containerd do?"

    It asks `cp1` first, because `w1` serves no endpoint and `cp1` is first in `endpoints`. The
    connection fails, and containerd goes on to `cp2`. The pull succeeds if a push put the image
    on `cp2` too. That is why an image goes to every endpoint: each endpoint is the only copy
    while the others are away.

??? question "In an air gap, an operator pushes a new API server image to cp1 and cp2 while cp3 is down. cp3 comes back, and the operator delivers the Cluster document that names the image. Does cp3 start its API server?"

    Yes. `cp3` asks its own endpoint first and finds no such manifest. It then asks `cp1` and
    `cp2`, in the order of `endpoints`, and pulls from `cp1`. The image is then in the containerd
    of `cp3`, so its API server also starts again later. The registry of `cp3` still lacks the
    image: with `cp1` and `cp2` both away, no other node can pull it.
    `chalkctl k8s registry-list` shows the gap, as a row that `cp3` lacks, and the same push
    again closes it.

??? question "An operator retires the worker w7. The node still runs for a few minutes, and its containerd holds an open connection to cp1. Can it still pull?"

    No. The registry reads the retired names at every request, so the next request of `w7` gets
    403 with a message that holds `this one is revoked: w7 is retired`, and the registry closes
    the connection. A verification at the handshake alone would have let the open connection
    read on.

??? question "An air-gapped cluster mirrors docker.io, ghcr.io and registry.k8s.io. A pod names an image of quay.io, and an admin has pushed that image to every endpoint below quay.io. Does the pod start?"

    No. containerd mirrors whole hosts, and no node has a hosts file for `quay.io`, so containerd
    asks `quay.io` itself and gets no answer. The image is in the registry and no node looks
    there. Adding `quay.io` to `mirrors` and delivering the config to every node restarts
    `k8s-registry-mirrors.service`, which writes the missing file. The next pull finds it.

??? question "An attacker has root on a worker and wants every control plane to run a changed API server. What does the node's access to the registry give them?"

    Every image to read, and nothing to write. The worker holds a node certificate, which the
    node issuer issued. The registry treats such a certificate as a node's, whatever role its
    Organization claims, and refuses the push with 403. The socket that asks for no certificate
    exists on serving nodes alone, and it refuses uploads. The `Cluster` document also pins the
    API server by its digest, so a changed image under the same tag would not be the one a
    control plane pulls.

## Homework

Each exercise needs a checkout of chalkos-k8s and Nix, and no virtual machine. Run the commands
in the development shell, which `nix develop` opens.

### Observe: who may upload

About 10 minutes. `TestRegistry` begins an upload as six callers. `anyone` presents no
certificate. `reader` holds a client file of the reader role. `node` holds a node certificate.
`node admin` holds a certificate of the node issuer whose Organization claims the admin role.
`e2e` holds the node certificate and also sends a user name and a password. `basic` sends the
same password without a certificate.

Write down the status code each caller gets for
`POST /v2/docker.io/library/busybox/blobs/uploads/`. Then compare with the map of expected codes
in `pkg/registry/registry_test.go`. To see the registry answer, change the code expected for
`node` to `http.StatusOK` and run the test:

```sh
go test ./pkg/registry -run 'TestRegistry$'
```

??? success "What the test prints"

    ```text
    --- FAIL: TestRegistry (0.02s)
        registry_test.go:144: an upload as node: 403, want 200
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-k8s/pkg/registry	0.028s
    FAIL
    ```

    `anyone` and `basic` get 401, because a request without a certificate is refused before any
    role is asked. `reader`, `node`, `node admin` and `e2e` get 403: their certificates verify
    and are not of the admin role. A password changes nothing either way. Put the expected code
    back afterwards.

### Read: from documents to a hosts file

About 20 minutes. Read `registryFiles` and `RegistryMirrors` in `pkg/kubernetes/units/units.go`,
`Ordered` and `MirrorURLs` in `pkg/kubernetes/clusterregistry/registry.go`, and `Local` in
`pkg/registry/registry.go`. Answer from the code:

1. A host is in `mirrors` and has neither a `Mirror` nor a `Registry` document. Does it get a
   hosts file, and what does the file hold?
2. `k8s-registry-mirrors` runs when its unit has no node certificate among its credentials. What
   do the hosts files lack, and what does the registry answer a pull then?
3. Why does `RegistryMirrors` write a new directory and exchange it with the old one, when it
   could write each file in place?
4. Which requests does the registry's socket serve, and what decides who may send them?

??? success "Answers"

    1. Yes. `MirrorURLs` returns the endpoints for every mirrored host, and `registryFiles`
       hands them to `HostsTOML` as the places that come first. The file holds the host as
       `server` and one entry for each endpoint, with `override_path`, the cluster CAs and the
       client file.
    2. `nodeCredential` returns nothing, so no client file is written and the entries carry no
       `client` line. containerd then presents no certificate, and the registry answers 401 with
       `reading the registry needs a certificate of the cluster CA, a node's or a client
       file's, or of a reader CA`. containerd goes on to the next place.
    3. containerd reads the files at every pull. Written in place, a pull could read a file that
       is half written, or a directory that is half empty. With the exchange every file it opens
       is complete. A pull that runs during the exchange can still read a `hosts.toml` of the old
       set and then the certificates of the new one, and the next attempt reads the new set only.
       When a document cannot be read, nothing is exchanged and the old files stay.
    4. Reads, the deletion of a manifest by its digest, and a collection. It refuses uploads
       with 405. No certificate is asked for: the socket's mode is 0660, so the registry's user
       and group connect. The hooks of the three operations run with the group `k8s-registry`.

### Change: a node that serves no endpoint

About 15 minutes. `TestRegistryHostsClusterRegistry` in `pkg/kubernetes/units/units_test.go`
builds the hosts files of a node at `192.0.2.12`, which is the second endpoint of its
`ClusterRegistry`. Change the node's address in the `Network` document to `192.0.2.13/24`, so
that it serves no endpoint. Predict the order of the entries, run the test and read what it
prints. Then change what the test wants until it passes.

```sh
go test ./pkg/kubernetes/units -run TestRegistryHostsClusterRegistry
```

??? note "A hint"

    The failure prints the map that `registryFiles` returned, as one quoted string for each
    file. Look for the order of the two `[host."https://…:5000/v2/docker.io"]` entries.

??? success "The change"

    The failure starts:

    ```text
    --- FAIL: TestRegistryHostsClusterRegistry (0.00s)
        units_test.go:235: hosts = map["docker.io/hosts.toml":"server = \"https://registry-1.docker.io\"\n\n[host.\"https://[fd00::11]:5000/v2/docker.io\"]\n
    ```

    The node serves no endpoint, so `Ordered` returns the endpoints as the document lists them:
    `fd00::11`, then `192.0.2.12`. The `Mirror`'s endpoint still follows them. Swap the two
    `fmt.Sprintf(endpoint, …)` lines of each host in `want`, and the test passes. Undo both
    changes afterwards.

To see the whole mechanism on virtual machines,
[Run the home lab without internet access](../../guides/home-lab-air-gap.md) switches the home
lab to the cluster registry and cuts its connection.

## Next

[Chapter 3, Bringing up a control plane](bringing-up-a-control-plane.md), follows the static
pods whose images step 6 pulled.

These pages go deeper:

- [Serve images from the cluster registry](../../k8s/cluster-registry.md) adds listing, deleting
  and a disk of the registry's own.
- [Build an air-gapped cluster](../../guides/air-gapped.md) covers the OS image, chalkctl, the
  time and the upgrades of such a cluster.
- [Registries and mirrors](https://chalkos.dev/operate/registries/) describes the `Mirror` and
  `Registry` documents, which chalkd reads for OS images too.
- [Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/),
  a deep dive of the chalkos course, explains the lists that the registry reads at every request.
