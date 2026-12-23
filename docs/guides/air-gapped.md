---
title: "Build an air-gapped cluster"
description: "Run a chalkos-k8s cluster without internet access: what to bring in, in which order, and how to upgrade it later"
---

# Build an air-gapped cluster

This guide runs a chalkos-k8s cluster on a network without internet access. Everything the nodes
would fetch from the internet comes in from a connected machine instead: the OS image, the
installer, chalkctl, the container images and the time. At the end the cluster runs, every node
pulls its container images from the cluster registry on the control planes, and its clocks follow
a time server inside the air gap. The last sections cover upgrades, new images and the limits.

The guide uses the cluster of [Build a cluster on real machines](cluster-on-machines.md): the
`cluster-metal` template's three control planes `cp1`, `cp2` and `cp3` at `192.168.1.11` to
`192.168.1.13`, with the network's router at `192.168.1.1`. Read that guide first; this one lists
what changes. The guide builds the cluster's own image, so that the image and the installer carry
the cluster CA as their Bootstrap CA. A published chalkos-k8s image works too, and
[Bring a published image across](#bring-a-published-image-across) carries it.

## What comes in from outside

A chalkos-k8s cluster takes four things from the internet by default. In an air gap, each comes
from somewhere else:

| What | Default source | In the air gap |
| --- | --- | --- |
| The OS image and the installer | built with Nix, which downloads the sources, or pulled from a release | built or pulled on a connected machine, and carried in as image directories or OCI layouts |
| chalkctl | the chalkos flake or a chalkos release | its static program, copied from a connected machine |
| Container images | the registries the `Cluster` document's images name | the cluster registry on the control planes, filled with `chalkbuild copy` |
| Time | `ptbtime1.ptb.de` to `ptbtime3.ptb.de` over NTS | a time server inside the air gap, named in a `TimeSync` document |

chalkctl needs no internet. It reaches the nodes at the addresses of the cluster files, reads the
image directories the cluster files name, and holds the cluster's secrets on the workstation. An
image directory carries the flavor's descriptor, so the bring-up and the `chalkctl k8s` operations
work from it too. The installer holds no config and fetches nothing outside the air gap:
`chalkctl install` sends it an image directory, or it pulls the image from a registry inside the
air gap.

The nodes need no DNS names either, as long as every address chalkos-k8s uses is an IP address:
the cluster files', the `Endpoint` documents', the `ClusterRegistry`'s endpoints and the
`TimeSync`'s servers. Names outside the cluster do not resolve, in pods or on the nodes. CoreDNS
forwards every name outside the cluster to the resolvers of the node's `/etc/resolv.conf`, so keep
a resolver inside the air gap that the nodes' `Network` documents name, such as the network's
router.

## Before you begin

- You followed [Build a cluster on real machines](cluster-on-machines.md) up to its install, or
  know its steps.
- A connected machine with Nix builds the images, as the
  [build host](https://chalkos.dev/get-started/requirements/#build-host) describes, and has chalkbuild and [yq](https://github.com/mikefarah/yq).
- The workstation inside the air gap has chalkctl, chalkbuild, kubectl, jq and yq. Copy
  chalkctl's static program as [Get chalkctl](https://chalkos.dev/operate/workstation/#get-chalkctl)
  describes.
- The workstation inside the air gap reaches every control plane on chalkd's port and on the
  cluster registry's port, TCP 5000.
- A time server answers NTP inside the air gap, such as a clock with a GPS receiver or a
  chalkos-router router, as [Serve time with NTP](https://router.chalkos.dev/configure/time-server/)
  shows. A chalkos-k8s node runs no NTP server for other machines.
- A way to carry files into the air gap, such as a USB disk.

## Prepare on a connected machine

In the repository of the cluster, build the image and the installer as the tab "Your own image" of
[Get the image and the installer](cluster-on-machines.md#get-the-image-and-the-installer)
describes, with the cluster CA in `bootstrap-ca.pem`:

```sh
nix build .#node-metal -o images/node-metal
nix build .#installer -o installer
```

Then list the container images in `refs.txt`: every image of the `Cluster` document, each with
the digest it pins, and the images of your workloads and of your `Addon` documents' objects, each
with its digest. Copy them into `images/containers/` with `chalkbuild copy`, as
[Copy the cluster's images](../k8s/cluster-registry.md#copy-the-clusters-images) describes:

```sh
yq 'select(.kind == "Cluster") | .spec.images[]' cluster/cluster.yaml >refs.txt
echo docker.io/library/nginx:1.27@sha256:<digest> >>refs.txt    # each of your workloads' images
chalkbuild copy --refs refs.txt --to images/containers
```

`refs.txt` travels with the repository, because the push inside the air gap runs over the same
list.

Copy the repository to the disk you carry in, `<carry>`, with the builds as directories rather
than the links `nix build` makes, and chalkctl's program beside it. Leave out `keys/`, which holds
the Secure Boot keys of
[Sign the image and the installer](../k8s/secure-boot.md#sign-the-image-and-the-installer):
whoever holds the db key decides what the machines boot, and the air gap needs only the signed
builds, so the keys stay offline with the connected machine:

```sh
rsync -aL --exclude keys/ ./ <carry>/cluster/
cp "$(nix build --no-link --print-out-paths github:chalkos-dev/chalkos/<rev>#chalkctl)/bin/chalkctl" \
  <carry>/chalkctl
cp "$(nix build --no-link --print-out-paths github:chalkos-dev/chalkos/<rev>#chalkbuild)/bin/chalkbuild" \
  <carry>/chalkbuild
```

`<rev>` is the chalkos revision that the cluster's `flake.lock` pins, so chalkctl, chalkbuild and
the image match. The copy holds the cluster files, the config files, `cluster.json`,
`cluster.pub.json`, `refs.txt`, the image, the installer and the container images.

## Bring a published image across

Your own build is an image directory already, and the copy above carries it. A chalkos-k8s release
publishes one image per Kubernetes minor and platform below `ghcr.io/chalkos-dev/chalkos-k8s`,
such as `k8s-1-37-metal`, and lists each with its digest in the release notes. The digest covers
the images of x86-64 and arm64, and the notes also list the digest of each. Check its signature
on the connected machine with the `cosign verify` command of the release notes. Inside the air
gap, the digest that the cluster files name is what you trust: every pull checks the image's
parts against it.

A published image carries no Bootstrap CA. chalkos-k8s publishes no installer: take the installer
of the chalkos release that the chalkos-k8s release builds on, as
[Download chalkctl and the installer](https://chalkos.dev/get-started/releases/#download-chalkctl-and-the-installer)
shows, or build your own. chalkos's installer boots x86-64 machines only. For arm64 machines, build
it yourself on an arm64 builder, with [`system`](https://chalkos.dev/reference/mkimages/#system) set
to `aarch64-linux`.

### As an image directory

[`chalkbuild pull`](https://chalkos.dev/reference/cli/chalkbuild_pull/) writes the image into an
image directory, as `nix build` makes one, and checks every part as a node does. Pull it into the
repository before the copy, with the reference and digest of the release notes:

```sh
chalkbuild pull ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal:<tag>@sha256:<digest> images/node-metal
```

This pulls the x86-64 image. Add `--arch arm64` for the arm64 one. `images/node-metal` must not
exist yet, so pull before you build there or after you remove the build's link. Name the directory
as the image's source in `chalkos.yaml`, `node-metal: {source: {directory: images/node-metal}}`.
chalkctl then reads the image without a network and sends it to the installer and, on an upgrade, to
each node.

### As an OCI layout for the cluster registry

Once the control planes run, the cluster registry serves the OS image to chalkctl and the nodes
under its canonical reference.
[`chalkbuild copy`](https://chalkos.dev/reference/cli/chalkbuild_copy/) copies the images of both
architectures into an OCI layout and keeps the digest of the release notes:

```sh
chalkbuild copy --to oci/os ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal:<tag>@sha256:<digest>
```

To carry one architecture only, use that image's digest from the release notes, here and in every
step below. Carry `oci/os` across. Inside the air gap, copy it to every control plane with an admin
client file, whose cluster CA verifies the registry:

```sh
chalkctl client new --name push --role admin --ttl 8h --out admin.json --secrets cluster.json
chalkbuild copy --from oci/os --client-file admin.json \
  --to 192.168.1.11:5000 --to 192.168.1.12:5000 --to 192.168.1.13:5000 \
  ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal:<tag>@sha256:<digest>
```

Then add the `Mirror` of `ghcr.io` and the `Registry` documents of the endpoints, and name the
image by its digest in `chalkos.yaml`,
`node-metal: {source: {oci: "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal@sha256:<digest>"}}`, as
[Serve the cluster's OS images](../k8s/cluster-registry.md#serve-the-clusters-os-images)
describes. chalkctl and every node read the image from the cluster registry through those
documents, and never reach ghcr.io. The first control planes install from an image directory,
because no registry runs before them.

A registry of the site's own inside the air gap serves the image too. Copy the layout there with the
same command, `--to registry.site.example` and no `--client-file`, and name the image
`registry.site.example/ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal@sha256:<digest>`. A registry
that asks for credentials needs them on each node, in a `Registry` document, as
[Registries and mirrors](https://chalkos.dev/operate/registries/) describes.

The layout holds no cosign signatures. To keep them with the image, copy it with
`cosign copy <source> <destination>` from a machine that reaches both registries, such as one in a
network between the air gap and the internet. `cosign verify` then checks the image in the site's
registry.

## Give the nodes a time server

A node checks every certificate against its clock, and the default time servers are on the
internet. Name the time server inside the air gap in a `TimeSync` document that every node gets:

```yaml title="cluster/time.yaml"
apiVersion: time.chalkos.dev/v1alpha1
kind: TimeSync
metadata: {name: default}
spec:
  servers:
    - {host: 192.168.1.1, nts: false}
```

Replace `192.168.1.1` with your time server's address. `nts: false` takes plain NTP, which most
local time servers serve; leave it out for a server with NTS. A node without a reachable server
keeps its clock running from where it stands, and its clock drifts.

## Turn the cluster registry on

The cluster registry runs on the control planes and serves the container images to every node.
Add a `ClusterRegistry` that every node gets, with the static address of every control plane and
every host the cluster's images come from:

```yaml title="cluster/cluster-registry.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: ClusterRegistry
metadata: {name: cluster}
spec:
  mirrors: [docker.io, ghcr.io, registry.k8s.io]
  endpoints: [192.168.1.11, 192.168.1.12, 192.168.1.13]
```

[Write the ClusterRegistry](../k8s/cluster-registry.md#write-the-clusterregistry) explains the
fields. Check the files against the image, which chalkctl reads from its directory without a
network:

```sh
chalkctl validate
```

## Install the nodes

Install the three nodes as
[Build a cluster on real machines](cluster-on-machines.md#install-the-nodes) describes. The cluster
files' image is a directory, `images/node-metal`, which chalkctl reads without a network, or a
reference in the site's registry. Each control plane starts `k8s-registry.service` at its first
boot, and every node follows the time server of the `TimeSync`. Do not bring the cluster up yet:
the control plane's images are not in the registry.

## Push the images

Push every image you carried in to every control plane, as
[Push the images](../k8s/cluster-registry.md#push-the-images) describes. Issue an admin client
file from `cluster.json` and push the images of the `refs.txt` you carried to the three control
planes:

```sh
chalkctl client new --name push --role admin --ttl 8h --out admin.json --secrets cluster.json --overwrite
chalkbuild copy --from images/containers --refs refs.txt --client-file admin.json \
  --to 192.168.1.11:5000 --to 192.168.1.12:5000 --to 192.168.1.13:5000
```

`chalkbuild copy` prints a line for each image and endpoint, such as `copied
registry.k8s.io/pause:3.10.2@sha256:f548… to 192.168.1.11:5000`. Check that every endpoint holds
every image:

```sh
chalkctl k8s registry-list --cluster cluster
```

`registry-list` prints a row per node, repository and tag, with the digest the node holds. Every
image shows once for each of `cp1`, `cp2` and `cp3`. Run the push again when an endpoint's rows lack an image; it skips the
images the endpoints hold already.

## Bring the cluster up

Bring the cluster up and write a kubeconfig, as
[Bring the cluster up](cluster-on-machines.md#bring-the-cluster-up) describes:

```sh
chalkctl config apply --cluster cluster --secrets cluster.json
chalkctl k8s kubeconfig --cluster cluster --secrets cluster.json
```

The control planes pull their images from the cluster registry, each from its own endpoint first.

## Cut the connection

A cluster prepared on a connected network may have reached the internet while you set it up.
containerd tries the cluster registry first, then the host's `Mirror` and the host itself, so an
image missing from the registry goes unnoticed while the network reaches the host.
`chalkctl k8s registry-list` showing every image on every endpoint before the bring-up shows that
the cluster does not depend on the registries outside. Cut that path now, on the network's router
or firewall, and leave the workstation's path to the nodes. The cluster needs nothing from outside
afterwards: its images are in the registry, and its time and names come from inside the air gap.

## Check that it worked

The nodes are `Ready` and the cluster's pods run:

```sh
export KUBECONFIG=$PWD/kubeconfig
kubectl get nodes
kubectl get pods -A
```

`chalkctl k8s registry-list` shows every image on every endpoint. The `time:` line of
`chalkctl status cp1` names the air gap's time server as the one the clock follows, such as
`time: synchronised to 192.168.1.1` followed by the offset. A pod whose image is not in the
registry fails to pull it, because containerd finds it neither in the cluster registry nor at its
host.

## Upgrade and change the cluster later

Every change that brings something new starts on the connected machine.

### Upgrade the OS image

Set the tag of `inputs.chalkos-k8s.url` in the cluster's `flake.nix` to the new release, run
`nix flake update chalkos-k8s` and enter the shell again with `nix develop`, so that the connected
machine's chalkbuild matches the release. Carry the release's chalkctl and chalkbuild in with the
image, as [Prepare on a connected machine](#prepare-on-a-connected-machine) copies them.

Build or pull the new image on the connected machine, bring it across as
[Bring a published image across](#bring-a-published-image-across) describes, and point the cluster
files' image at its directory or its reference by digest. Then roll it out with
`chalkctl upgrade`, as [Upgrade nodes](https://chalkos.dev/operate/upgrade/) describes. chalkctl
sends an image directory to each node; from the cluster registry or the site's registry, each
node pulls the image itself.

### Move to a new Kubernetes release

Copy the new release's images with `chalkbuild copy`, carry them in, and push them to every endpoint before
you deliver the `Cluster` document that names them. A control plane cannot start an image the
registry lacks, so its trial ends in a rollback.
[Upgrade Kubernetes](../k8s/upgrade-kubernetes.md) describes both steps of a release: the control
plane's images through config, then the kubelets through the OS image of the new minor.

### Add and remove images

Copy a workload's image, carry it in and push it to every endpoint before you deploy the pods that
run it. Delete images you no longer run with `chalkctl k8s registry-delete --image`, and free their
space with `chalkctl k8s registry-gc`, as
[Delete images and free space](../k8s/cluster-registry.md#delete-images-and-free-space)
describes. Keep the images of the previous release until the new one has proven itself: a rollback
of the `Cluster` document names them again, and a node that lacks them pulls them.

### Add a control plane

Add its address to the `ClusterRegistry`'s endpoints, apply the config to every installed node,
install the new node and push every image to it, as
[Add or remove a serving node](../k8s/cluster-registry.md#add-or-remove-a-serving-node)
describes.

## Limits

- Nothing outside the cluster registry's `mirrors` reaches the nodes. A pod that names an image of
  another host fails to pull it.
- The cluster registry serves OS images only once the control planes run, so their first install
  takes an image directory or a site registry.
- The copies take more space than the nodes use, because `--all` copies every platform of each
  image's list.
- A time server without a reference clock keeps the nodes' clocks together, but they drift from
  real time with its clock. Certificates are checked against these clocks, so a production air gap
  takes its time from a reference clock.
- Names outside the cluster do not resolve. Anything that needs one, such as a webhook of an
  external service, needs that service and its name inside the air gap.

## What next

- [Serve images from the cluster registry](../k8s/cluster-registry.md) covers the
  registry's endpoints, its disk, its failures and the `chalkctl k8s registry-*` operations.
- [Registries and mirrors](https://chalkos.dev/operate/registries/) covers a mirror of your own
  inside the air gap, which the nodes try after the cluster registry.
- [chrony keeps the clock with authenticated servers](https://chalkos.dev/how-it-works/node/networking/#chrony-keeps-the-clock-with-authenticated-servers)
  explains how a node keeps its clock.
