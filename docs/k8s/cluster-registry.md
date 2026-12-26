---
title: "Serve images from the cluster registry"
description: "Serve container images and chalkos OS images from the cluster's own nodes to a cluster that cannot reach their registries"
---

# Serve images from the cluster registry

The cluster registry serves container images from the cluster's own nodes, so a Kubernetes cluster
without a connection to the images' registries still pulls them. `chalkos-k8s-registry` runs on
each node whose address the `ClusterRegistry` document lists, and containerd on every node looks
there first for the images of the hosts the document mirrors. This page writes the document, copies
the cluster's images with `chalkbuild copy`, pushes them with an admin client file, and lists,
deletes and collects them with the operations `chalkctl k8s registry-list`, `registry-delete` and
`registry-gc`. The registry serves the nodes' chalkos OS images too, to chalkd and chalkctl, and
lets the nodes of another cluster read them. The guides [Build an air-gapped cluster](../guides/air-gapped.md) and
[Run the home lab without internet access](../guides/home-lab-air-gap.md) use these steps.

A cluster that reaches the registries, or a mirror on its network that holds every image, needs no
cluster registry; the `Mirror` and `Registry` documents cover those.

The examples come from a lab cluster whose control planes `cp1`, `cp2` and `cp3`, at
`192.168.1.11` to `192.168.1.13`, serve the registry and whose worker `w1` pulls from it.

## Before you begin

- The nodes run a chalkos-k8s image that carries the cluster registry. Every image does unless
  its author set `chalkos.k8s.registry.enable` to false, which leaves out the kind
  `ClusterRegistry`, the registry and its operations.
- The workstation has the cluster's secrets file, which issues an admin client file for pushing.
- The workstation reaches every endpoint on the registry's port, TCP 5000 by default.
- chalkbuild, jq and yq are on the workstation, and the workstation reaches the images' registries or
  holds the copies that [Copy the cluster's images](#copy-the-clusters-images) made on a machine
  that reaches them.

## Write the ClusterRegistry

One `ClusterRegistry` document turns the cluster registry on. Every Kubernetes node of the cluster
gets the same one:

```yaml title="cluster/cluster-registry.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: ClusterRegistry
metadata: {name: cluster}
spec:
  mirrors: [docker.io, ghcr.io, registry.k8s.io]
  endpoints: [192.168.1.11, 192.168.1.12, 192.168.1.13]
  port: 5000
```

`mirrors` lists the registry hosts whose images come from the cluster registry first, as image
references name them and without a port; `docker.io` is Docker Hub. The registry holds each image
below its host's name: `docker.io/library/nginx:1.27` is
`<endpoint>:5000/docker.io/library/nginx:1.27`. containerd mirrors whole hosts, so it looks for
every image of a mirrored host in the cluster registry first. In an air-gapped cluster, `mirrors`
holds every host the `Cluster` document's images come from: `registry.k8s.io` for the control
plane, CoreDNS and the pod sandbox, and `ghcr.io` for flannel.

`endpoints` lists IP addresses, without names or ports, in the order nodes pull from them. A node
serves the cluster registry when one of its static addresses, the `Address=` values of its
`Network` documents, is an endpoint, and every control plane must serve it. The image refuses a
control plane whose addresses are missing:

```text
the control plane <node> serves the cluster registry, but the ClusterRegistry's endpoints name none of its static addresses (<addresses>); add one of them to the endpoints and apply the config to every node
```

`port` is 5000 by default and must be 1024 or above, because the registry runs without privileges.

`readerCAs` lists the CAs of other clusters whose nodes and client files may read from the
registry, as [Let another cluster read the images](#let-another-cluster-read-the-images) describes.
It is empty by default.

A serving node runs `k8s-registry.service` as the user `k8s-registry`, keeps its images in
`/var/lib/k8s-registry` and opens the port with the firewall table `inet k8s-registry`. containerd
pulls from the node's own endpoint first, then from the other endpoints in the order of
`endpoints`, then from the host's `Mirror` and the host itself. It presents the node's certificate
and verifies the endpoint's node certificate by the cluster CAs.

## Apply the config to every node

A cluster that is not installed yet gets the document with its install, and each serving node
starts the registry at its first boot. A running cluster gets it with `chalkctl config apply` to
every Kubernetes node:

```sh
chalkctl config apply --cluster lab --secrets lab.json
```

The delivery restarts `k8s-registry-mirrors.service` on every node, which rewrites containerd's
hosts, and starts `k8s-registry.service` on the serving nodes. containerd reads its hosts at every
pull, so the kubelet keeps running.

## Copy the cluster's images

The `images` block of the `Cluster` document names every image the control plane, CoreDNS, the pod
sandbox and flannel run, each pinned by its digest. List them in `refs.txt`, add the images of
your workloads and of your `Addon` documents' objects, each with its digest, and copy them into
`images/containers/` with
[`chalkbuild copy`](https://chalkos.dev/reference/cli/chalkbuild_copy/):

```sh
refs=$(yq 'select(.kind == "Cluster") | .spec.images[]' cluster/cluster.yaml)
refs="$refs docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
printf '%s\n' $refs >refs.txt
chalkbuild copy --refs refs.txt --to images/containers
```

`chalkbuild copy` prints a line for each image:

```text
copied registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773 to images/containers
…
copied docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec to images/containers
```

It copies every platform of an image's manifest list and keeps each manifest's bytes, so the
digests stay the ones you pinned. `images/containers/` becomes one OCI image layout that holds every
image. A reference without a digest fails. An image the directory holds already shows as
`images/containers holds <ref> already`, so you can run the command again after you add a
reference.

## Push the images

The registry accepts pushes from a client certificate of the admin role, as `chalkctl client new`
issues one; an operator's client file reads the registry but does not push. Write an admin client
file that expires after 8 hours:

```sh
chalkctl client new --name push --role admin --ttl 8h --out admin.json --secrets lab.json
```

Then push every image of `refs.txt` to every endpoint of the `ClusterRegistry`, with one `--to` for
each endpoint:

```sh
chalkbuild copy --from images/containers --refs refs.txt --client-file admin.json \
  --to 192.168.1.11:5000 --to 192.168.1.12:5000 --to 192.168.1.13:5000
```

```text
copied registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773 to 192.168.1.11:5000
copied registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773 to 192.168.1.12:5000
copied registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773 to 192.168.1.13:5000
…
```

Each image goes below its host's name, such as
`192.168.1.11:5000/registry.k8s.io/pause:3.10.2`. `--client-file` presents the admin certificate,
and the client file's cluster CAs verify the node certificates the endpoints serve. Write an IPv6
endpoint in brackets, such as `--to '[fdc8:a1b2:c3d4:ff::11]:5000'`. When a push fails, for
example to an endpoint that is down, the command prints the error, goes on with the other copies
and exits with 1; run it again once the endpoint is back, and it skips the images the endpoints
hold already.

A pod that runs `busybox:1.37.0` or `docker.io/library/busybox:1.37.0` then pulls it from the
cluster registry. Nothing copies images between the endpoints, so each image goes to each endpoint,
and an endpoint that was down during a push lacks the image until it is pushed there again;
containerd pulls it from the next endpoint meanwhile. When you change an image of the `Cluster`
document later, copy and push the new one before you deliver the document: a control plane cannot
start an image the registry lacks.

The registry refuses a push of another role with `writing to the registry needs a client
certificate of the admin role`, and any request without a certificate of the cluster CA with
`reading the registry needs a certificate of the cluster CA, a node's or a client file's, or of a
reader CA`. It reads the node's trust at every request, so a revoked client file or a rotated cluster
CA takes effect at once.

## Serve the cluster's OS images

chalkd pulls an upgrade's image from the cluster registry as it pulls from any mirror. The images
keep their canonical references, such as `ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal`, and
the registry holds them below the host's name, as it holds container images. `chalkbuild copy`
copies the published images, and `chalkbuild push` pushes those you build yourself.

The steps reuse the client file `admin.json` of [Push the images](#push-the-images).

### Pull the images outside

List the images in `os-refs.txt`, one on each line, by the tag and digest of the release notes. On
a machine that reaches ghcr.io, copy them into an OCI layout:

```sh
echo "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal:<tag>@sha256:<digest>" >os-refs.txt
chalkbuild copy --refs os-refs.txt --to images/os
```

The digest covers the images of x86-64 and arm64. `chalkbuild copy` copies both and keeps every
manifest as the registry serves it, so the digest stays the published one. To serve one architecture
only, use that image's digest from the release notes, here and in the cluster files.

### Push them to every endpoint

The registry takes pushes from an admin certificate alone. `--client-file` presents the certificate
of a client file and verifies the registry by its cluster CA:

```sh
chalkbuild copy --from images/os --refs os-refs.txt --client-file admin.json \
  --to 192.168.1.11:5000 --to 192.168.1.12:5000 --to 192.168.1.13:5000
```

`chalkctl k8s registry-list` then lists each image by its tag.

An image you build yourself goes to each endpoint with
[`chalkbuild push`](https://chalkos.dev/reference/cli/chalkbuild_push/), from the layout
`chalkbuild oci` writes. The command prints the image's reference by digest, which the cluster files
name. chalkbuild takes IPv6 endpoints in brackets:

```sh
chalkbuild push --client-file admin.json images/oci/node-metal \
  "[fdc8:a1b2:c3d4:ff::11]:5000/ghcr.io/alice/node-metal:1"
```

### Point the nodes at the registry

Two kinds of documents send chalkd to the cluster registry. A `Mirror` of `ghcr.io` lists the
endpoints. Each endpoint's path, `/v2/ghcr.io`, names the API root below which the registry keeps
ghcr.io's images. A `Registry` for each endpoint verifies the endpoint by the cluster CAs and
presents the node's certificate:

```yaml title="cluster/os-images.yaml"
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec:
  registry: ghcr.io
  endpoints:
    - https://192.168.1.11:5000/v2/ghcr.io
    - https://192.168.1.12:5000/v2/ghcr.io
    - https://192.168.1.13:5000/v2/ghcr.io
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cp1-registry}
spec:
  host: "192.168.1.11:5000"
  ca: cluster
  clientCertificate: cluster
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cp2-registry}
spec:
  host: "192.168.1.12:5000"
  ca: cluster
  clientCertificate: cluster
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cp3-registry}
spec:
  host: "192.168.1.13:5000"
  ca: cluster
  clientCertificate: cluster
```

Every node gets the file. chalkctl reads the image through the same documents: a command with
`--secrets` presents an admin certificate from the secrets file, and the others present the
certificate of the client file, as
[Know what `cluster` means for each reader](https://chalkos.dev/operate/registries/#know-what-cluster-means-for-each-reader)
describes. Name the image by its digest in the cluster files,
`node-metal: {source: {oci: "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal@sha256:<digest>"}}`,
check the files and deliver them:

```sh
chalkctl validate --cluster lab
chalkctl config apply --cluster lab --secrets lab.json
```

Stage the image on one node to check the pull, and look for the source in chalkd's log:

```sh
chalkctl upgrade --cluster lab cp1 --until stage --secrets lab.json
chalkctl logs cp1 --unit chalkd.service | grep 'pulled from'
```

The line ends in `pulled from ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal@sha256:<image digest>`,
the canonical reference, whichever endpoint served the image. `<image digest>` is the digest of the
image for the node's architecture. It differs from the digest in the cluster files when that one
covers both architectures; the release notes list the digest of each. chalkd tries the endpoints in
the order of the `Mirror`, then ghcr.io itself. A pull that fails at every endpoint names each one
it passed over. `chalkctl node activate cp1`, or a full `chalkctl upgrade`, goes on from there.

### Let another cluster read the images

The nodes of another cluster, such as edge routers of a cluster `edge`, hold certificates of their
own cluster CA, which the registry refuses. Add that CA to `readerCAs`, and the registry lets
its node and client certificates read. They never push, delete or collect garbage, whatever their
role. The lab's revocation lists do not cover them.

`chalkctl context show --ca` prints the cluster CA of a context's client. A workstation without
the contexts `lab` and `edge` issues itself a reader client of each cluster first, which
`chalkctl client new` writes into a context named after the cluster:

```sh
chalkctl client new --name alice --role reader --secrets lab.json
chalkctl client new --name alice --role reader --secrets edge.json
chalkctl context show lab --ca    # the ca of edge's Registry documents
chalkctl context show edge --ca   # an entry of lab's readerCAs
```

Add the edge CA to the lab's `ClusterRegistry` and apply the lab's config. Each serving node
restarts its registry with the new list:

```yaml title="cluster/cluster-registry.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: ClusterRegistry
metadata: {name: cluster}
spec:
  mirrors: [docker.io, ghcr.io, registry.k8s.io]
  endpoints: [192.168.1.11, 192.168.1.12, 192.168.1.13]
  readerCAs:
    - |
      -----BEGIN CERTIFICATE-----
      MIIB…
      -----END CERTIFICATE-----
```

The edge cluster's nodes get the same `Mirror` as the lab's. Their `Registry` documents give the
lab's CA as PEM in `ca`, because the edge nodes' own cluster CAs do not verify the lab's
registry:

```yaml
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: lab-cp1}
spec:
  host: "192.168.1.11:5000"
  ca: |
    -----BEGIN CERTIFICATE-----
    MIIB…
    -----END CERTIFICATE-----
  clientCertificate: cluster
```

`lab-cp2` and `lab-cp3` follow for the other endpoints. Apply the edge cluster's config. Its nodes
then pull through the lab's registry with their node certificates: chalkd the OS images, and
containerd the images of pods.

A PEM copied by hand follows no rotation. A rotation's refresh phase gives the nodes certificates
of the new CA, so the other cluster's pulls fail from then until its documents name the new CA:

- When the lab's cluster CA rotates, reissue the client of the context `lab` with
  `chalkctl client new --context lab` once `chalkctl rotate` reaches its guard. `chalkctl context
  show lab --ca` then prints the old and the new CA. Put both into the `ca` of edge's `Registry`
  documents and apply edge's config. After the finish, put the new CA alone.
- When the edge cluster's CA rotates, do the same with the context `edge` and the lab's
  `readerCAs`.

Hold off upgrades of the edge nodes between a rotation's refresh phase and that delivery. Their pods
cannot pull new images through the lab's registry in that time either.

## List the images on every node

`chalkctl k8s registry-list` asks every node of the cluster for the tags its registry holds and
lists each with its digest and node. Here the registry holds busybox alone:

```console
$ chalkctl k8s registry-list --cluster lab
registry-catalog registry-catalog on cp1                             OK  images: 1
registry-catalog registry-catalog on cp2                             OK  images: 1
registry-catalog registry-catalog on cp3                             OK  images: 1
registry-catalog registry-catalog on w1                              OK  serves no cluster registry
render  images                                              OK
NODE             REPOSITORY                                       TAG                  DIGEST
cp1              docker.io/library/busybox                        1.37.0               sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
cp2              docker.io/library/busybox                        1.37.0               sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
cp3              docker.io/library/busybox                        1.37.0               sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
```

Each node lists up to 1,024 repositories and 4,096 tags in total. The scan reads at most
2,048 pages of up to 1 MiB each, with an 8 MiB total across repository and tag pages.
Up to four digest lookups run at once. The complete result must fit the 1 MiB hook response.
If a limit is exceeded or pagination loops, the node returns `CATALOG_LIMIT` without partial
results. Check the registry directly and reduce the listing before retrying.

Each serving node lists what it holds, so an endpoint that lacks a tag, or holds it with another
digest, shows by its rows; push the image again to make the endpoints alike. With every image of
`refs.txt` pushed, each shows once for each serving node. A node that serves no
registry lists nothing, and manifests without a tag are not listed. While the registry of a serving
node is stopped, that node answers `RETRY`. chalkctl then asks it again until the operation's
`--timeout`, and fails without a list. The diagnostic `k8s-registry` lists one node's repositories:

```console
$ chalkctl node diag cp1 k8s-registry
{"repositories":["docker.io/library/busybox"]}
```

## Delete images and free space

Nothing deletes images on its own, so the registry's directory grows until images are deleted and
their blobs collected. `chalkctl k8s registry-delete` deletes an image on every serving node, named
by tag or digest below the registry's root. It deletes the manifest the reference names, with every
tag of it; a node that does not hold it counts as done:

```console
$ chalkctl k8s registry-delete --cluster lab --image docker.io/library/busybox:1.37.0
registry-delete registry-delete on cp1                              OK  deleted docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec and its tags
registry-delete registry-delete on cp2                              OK  deleted docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec and its tags
registry-delete registry-delete on cp3                              OK  deleted docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec and its tags
registry-delete registry-delete on w1                               OK  serves no cluster registry
cp1: deleted docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec and its tags
cp2: deleted docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec and its tags
cp3: deleted docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec and its tags
w1: serves no cluster registry
```

The layers stay on disk until `chalkctl k8s registry-gc` collects the blobs no manifest references
on every serving node:

```console
$ chalkctl k8s registry-gc --cluster lab
registry-gc registry-gc on cp1                                  OK  freed 2212725 bytes
registry-gc registry-gc on cp2                                  OK  freed 2212725 bytes
registry-gc registry-gc on cp3                                  OK  freed 2212725 bytes
registry-gc registry-gc on w1                                   OK  serves no cluster registry
cp1: freed 2212725 bytes
cp2: freed 2212725 bytes
cp3: freed 2212725 bytes
w1: serves no cluster registry
```

While a node collects, it serves pulls and refuses pushes and deletions with `the registry is
collecting garbage; write again once it finished`. A push whose layers went up before the
collection may fail at its manifest, because the collection removed them; run the collection when
no push is in progress, and push again what failed.

A chalkos-k8s release's image covers several architectures. Deleting it by its tag or by the digest
that covers them leaves the image of each architecture in the registry, and `registry-gc` keeps
their layers. Delete those images too, each with
`--image ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal@sha256:<digest>`; the release notes list
their digests.

Both operations need the admin role; `registry-list` needs a reader. The hooks behind them reach
the registry's Unix socket on each node as members of the group `k8s-registry`.

## Give the registry a disk of its own

The registry keeps its images on VAR by default. A `Volume` mounted at `/var/lib/k8s-registry`
gives it a disk of its own, in the file of each serving node:

```yaml title="nodes/cp1.yaml"
apiVersion: storage.chalkos.dev/v1alpha1
kind: Volume
metadata: {name: registry}
spec:
  disk: {model: "Samsung SSD 870*", type: ssd}
  format: xfs
  mountPoint: /var/lib/k8s-registry
```

The registry starts after the mount, and systemd gives the mounted file system to the registry's
user. A volume added later restarts the registry, which then stores on the volume; images pushed
before stay hidden on VAR below the mount, so push them again. When the volume's disk is missing,
the registry does not start on that node, and containerd moves on to the next endpoint.

## Add or remove a serving node

A change of the control planes changes `endpoints`, and every node needs the new document. To add a
control plane, add its address to `endpoints`, apply the config to every installed node, install
the new node and push every image again, so the new endpoint holds them. To remove one, take it out
of the cluster, then take its address out of `endpoints` and apply the config to the remaining
nodes; until then containerd passes over the missing endpoint.

To turn the cluster registry off, delete the `ClusterRegistry` document and apply the config to
every node. Each node stops the registry, closes its port and drops the endpoints from containerd's
hosts. The images stay in `/var/lib/k8s-registry`.

## Limits

- Nothing copies images between the endpoints; each push and deletion goes to every endpoint.
- containerd mirrors per host, so every image of a mirrored host is looked for in the cluster
  registry first.
- An endpoint is a node's static address, which its node certificate names, so a VIP cannot be one.
- chalkd and chalkctl read OS images from the cluster registry only through the `Mirror` and
  `Registry` documents of [Serve the cluster's OS images](#serve-the-clusters-os-images); nothing
  writes them from the `ClusterRegistry`.
- A PEM `ca` in another cluster's `Registry` documents, and the entries of `readerCAs`, follow no
  rotation by themselves.

## If something goes wrong

- The registry does not run on a node that should serve it. `chalkctl logs <node> --unit
  k8s-registry.service` shows its journal. A unit skipped on
  `ConditionPathExists=/run/chalkos/outputs/k8s-registry/registry.env` means none of the node's
  static addresses is in `endpoints`.
- `chalkctl k8s registry-list`, `registry-delete` or `registry-gc` repeats `RETRY in 5s` for a node
  with `the registry does not answer`. The node should serve the registry, but the registry is
  stopped or does not start. Stop the waiting command first: `registry-delete` and `registry-gc`
  hold the cluster's run lock while they wait, and `chalkctl config apply`, `node reboot` and
  `upgrade` refuse to start meanwhile. Then repair the registry as above and run the operation
  again. chalkctl asks the nodes one after another in the order of their names, so it has not
  reached the nodes after this one. Until it does, they keep an image that `registry-delete` should
  delete.
- The workstation cannot reach the port. `chalkctl node diag <node> nft-ruleset` shows the table
  `inet k8s-registry`, which opens it; a network firewall in front of the nodes must let TCP to the
  port through.
- Pods stay in `ErrImagePull`. `chalkctl k8s registry-list` shows whether the endpoints hold the
  image under the reference the pod names, and `chalkctl logs <node> --unit containerd.service` the
  URLs containerd tried.
