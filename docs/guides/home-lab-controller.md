---
title: "Manage the lab from inside it"
description: "Run the chalkos controller in the home lab's own Kubernetes cluster, hand it the lab and the router, change and upgrade them through Kubernetes objects, keep a way in for when the lab is down, and bring them back to chalkctl"
---

# Manage the lab from inside it

This guide moves the management of the [home lab](home-lab.md) into the lab itself. You install
the [chalkos controller](https://controller.chalkos.dev/) in the lab's Kubernetes cluster and hand
it both clusters, `edge` and `lab`, with `chalkctl cluster import`. Then you turn the router's NAT64
back on and upgrade the nodes and the router through Kubernetes objects, reach the router with
chalkctl while the lab is down, and bring both clusters back to chalkctl with
`chalkctl cluster export`. Plan two hours, most of it for the image builds and the node upgrades.

The controller runs as one pod in the lab. It reaches each node's chalkd on port 50000, as chalkctl
does, and reads the OS images from the lab's cluster registry, which serves the router too.

```mermaid
flowchart TB
    ws["workstation: kubectl, chalkctl"]
    router["router: chalkd on fdc8:a1b2:c3d4:1::1"]
    subgraph lab["Kubernetes cluster lab"]
        ctrl["chalkos-controller pod"]
        reg["cluster registry on each control plane, port 5000"]
        node1["node1, node2, node3: chalkd on fdc8:a1b2:c3d4:ff::1x"]
    end
    ws -.->|WireGuard, kubectl to the API's VIP| lab
    ctrl -->|chalkd, port 50000| node1
    ctrl -->|chalkd, port 50000, on the fabric| router
    node1 -->|OS images| reg
    router -->|OS images, with edge's CA| reg
```

Before the import, both clusters name their OS image by its digest in the cluster registry, since
the controller cannot read an image directory on your workstation, and the router gets its fabric
address, which pods reach, in place of `192.168.246.2` on the WAN network.

## Before you begin

- You have a running lab of three nodes from [Build a home lab](home-lab.md), switched to
  [Run the home lab without internet access](home-lab-air-gap.md): the router runs no NAT64, the
  control planes serve the cluster's container images.
- The WireGuard tunnel to the router is up, and you run every command in `homelab`, in the flake's
  shell, with the contexts `edge` and `lab`.
- You have an admin kubeconfig from [Bring the cluster up](home-lab.md#bring-the-cluster-up). It
  is valid for 8 hours; `chalkctl k8s kubeconfig -c lab --overwrite` writes a new one.

Both clusters run from the files, and the lab reaches no internet:

```console
$ chalkctl status -c edge
CLUSTER  FLAVOR  NODE    IMAGE                              BOOT     CONFIG          FENCE   PROBLEMS
edge     router  router  2faab9d7e929 (892dd382e1c3-dirty)  healthy  cluster files'  -       0
$ chalkctl status -c lab
CLUSTER  FLAVOR  NODE   IMAGE                              BOOT     CONFIG          FENCE  PROBLEMS
lab      k8s     node1  15c230ba420e (892dd382e1c3-dirty)  healthy  cluster files'  lab/2  0
lab      k8s     node2  15c230ba420e (892dd382e1c3-dirty)  healthy  cluster files'  lab/2  0
lab      k8s     node3  15c230ba420e (892dd382e1c3-dirty)  healthy  cluster files'  lab/2  0
$ chalkctl node diag node1 -c lab tcp-connect address=64:ff9b::101:101 port=443
no connection to 64:ff9b::101:101 port 443: network is unreachable
chalkctl: tcp-connect exited with status 1
```

## Push the OS images to the cluster registry

chalkd and the controller read an OS image from a registry by its reference. Write each image as
an OCI layout below `images/`, which `.gitignore` keeps out of git:

```console
$ chalkbuild oci images/router-metal images/oci/router-metal
wrote images/oci/router-metal, manifest sha256:93ddcc5ac4a374f1cb1120327f81933fb5b26cb85266fed4d28f24f3219c6bd2
$ chalkbuild oci images/node-metal images/oci/node-metal
wrote images/oci/node-metal, manifest sha256:babe6c8a2654c8734e82eebdbc0dd2d3cb23dfae12a7cb8dc07eafed7c18fbd6
```

Push both layouts to every control plane with an admin client file, under a name in `ghcr.io`
that the lab never pulls from there: a `Mirror`, below, sends every pull of `ghcr.io` to the
cluster registry. Replace `alice` with a name of your own:

```console
$ chalkctl client new -c lab --name push --role admin --ttl 8h --out admin.json --overwrite
wrote admin.json for push with the admin role; its certificate expires on 2026-12-11
$ for image in router-metal node-metal; do
    for endpoint in fdc8:a1b2:c3d4:ff::11 fdc8:a1b2:c3d4:ff::12 fdc8:a1b2:c3d4:ff::13; do
      chalkbuild push --client-file admin.json images/oci/$image "[$endpoint]:5000/ghcr.io/alice/$image:1"
    done
  done
[fdc8:a1b2:c3d4:ff::11]:5000/ghcr.io/alice/router-metal@sha256:93ddcc5ac4a374f1cb1120327f81933fb5b26cb85266fed4d28f24f3219c6bd2
…
[fdc8:a1b2:c3d4:ff::13]:5000/ghcr.io/alice/node-metal@sha256:babe6c8a2654c8734e82eebdbc0dd2d3cb23dfae12a7cb8dc07eafed7c18fbd6
```

`--overwrite` replaces the `admin.json` of the air-gapped lab, which may have expired. The
example's `.gitignore` keeps `admin.json`, which holds an admin key, out of git.
[Serve the cluster's OS images](../k8s/cluster-registry.md#serve-the-clusters-os-images) explains
the commands.

## Edit the files

### Pull the OS images from the cluster registry

Write `cluster/os-images.yaml` for the nodes. Its `Mirror` sends `ghcr.io` to the three
endpoints, and a `Registry` per endpoint verifies it by the cluster CA and presents the node's own
certificate:

```yaml title="cluster/os-images.yaml"
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec:
  registry: ghcr.io
  endpoints:
    - https://[fdc8:a1b2:c3d4:ff::11]:5000/v2/ghcr.io
    - https://[fdc8:a1b2:c3d4:ff::12]:5000/v2/ghcr.io
    - https://[fdc8:a1b2:c3d4:ff::13]:5000/v2/ghcr.io
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: node1}
spec: {host: "[fdc8:a1b2:c3d4:ff::11]:5000", ca: cluster, clientCertificate: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: node2}
spec: {host: "[fdc8:a1b2:c3d4:ff::12]:5000", ca: cluster, clientCertificate: cluster}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: node3}
spec: {host: "[fdc8:a1b2:c3d4:ff::13]:5000", ca: cluster, clientCertificate: cluster}
```

The router belongs to the cluster `edge`. It verifies the lab's registry by the lab's CA, and the
registry lets it read once the lab lists edge's CA in `readerCAs`. Write
`router/os-images.yaml` with the same `Mirror` and an empty `ca` in each `Registry`:

```yaml title="router/os-images.yaml"
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec:
  registry: ghcr.io
  endpoints:
    - https://[fdc8:a1b2:c3d4:ff::11]:5000/v2/ghcr.io
    - https://[fdc8:a1b2:c3d4:ff::12]:5000/v2/ghcr.io
    - https://[fdc8:a1b2:c3d4:ff::13]:5000/v2/ghcr.io
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: lab-node1}
spec:
  host: "[fdc8:a1b2:c3d4:ff::11]:5000"
  ca: ""
  clientCertificate: cluster
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: lab-node2}
spec:
  host: "[fdc8:a1b2:c3d4:ff::12]:5000"
  ca: ""
  clientCertificate: cluster
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: lab-node3}
spec:
  host: "[fdc8:a1b2:c3d4:ff::13]:5000"
  ca: ""
  clientCertificate: cluster
```

Fill in the lab's CA in the router's file, and add edge's CA to the `ClusterRegistry` of
`cluster/air-gapped.yaml`:

```sh
chalkctl context show lab --ca > lab-ca.pem
chalkctl context show edge --ca > edge-ca.pem
yq -i 'with(select(.kind == "Registry").spec.ca; . = load_str("lab-ca.pem") | . style="literal")' router/os-images.yaml
yq -i 'with(select(.kind == "ClusterRegistry").spec; .readerCAs = [load_str("edge-ca.pem")])' cluster/air-gapped.yaml
```

A CA copied this way follows no rotation:
[Let another cluster read the images](../k8s/cluster-registry.md#let-another-cluster-read-the-images)
says what to do when either CA rotates.

### Name the images, the new files and the router's address

In `chalkos.yaml`, name each image by the digest that `chalkbuild push` printed, add the two new
files, and give the router its fabric address, `fdc8:a1b2:c3d4:1::1`, which the lab's pods and the
workstation reach:

```diff title="chalkos.yaml"
   images:
     # nix build .#router-metal -o images/router-metal puts the image here.
-    router-metal: {source: {directory: images/router-metal}}
+    router-metal: {source: {oci: "ghcr.io/alice/router-metal@sha256:93ddcc5ac4a374f1cb1120327f81933fb5b26cb85266fed4d28f24f3219c6bd2"}}
 …
   files:
     - router/router.yaml
     - router/secrets.yaml
+    - router/os-images.yaml
 …
   machines:
-    router: {address: 192.168.246.2}
+    router: {address: "fdc8:a1b2:c3d4:1::1"}
 …
   images:
     # nix build .#node-metal -o images/node-metal puts the image here.
-    node-metal: {source: {directory: images/node-metal}}
+    node-metal: {source: {oci: "ghcr.io/alice/node-metal@sha256:babe6c8a2654c8734e82eebdbc0dd2d3cb23dfae12a7cb8dc07eafed7c18fbd6"}}
 …
     - bgp/secrets.yaml
+    - cluster/os-images.yaml
```

The router accepts chalkd's port only on the interfaces of `spec.management.interfaces`. Add
`fabric` to them, and keep `wan` as a way in when the tunnel is down:

```diff title="router/router.yaml"
 kind: Router
 metadata: {name: router}
 spec:
-  management: {interfaces: [wan, wg0]}
+  management: {interfaces: [wan, wg0, fabric]}
```

### Deliver the edits

Deliver the lab first. The router can read its image only once the lab's registry lists edge's
CA, so `chalkctl validate -c edge` fails until then with
`DENIED: reading the registry needs a certificate of the cluster CA, … or of a reader CA`:

```console
$ chalkctl validate -c lab
node1: valid for the image node-metal at ghcr.io/alice/node-metal@sha256:babe6c8a2654c8734e82eebdbc0dd2d3cb23dfae12a7cb8dc07eafed7c18fbd6 (node-metal on metal, root hash 15c230ba420e), config b16e156b901fc2112a4142148fcc9c118cfa300c03564bc5cc22515feda75669
…
$ chalkctl config apply -c lab
…
node1: config 4 added, 0 removed, 1 changed
…
node1 runs config b16e156b901fc2112a4142148fcc9c118cfa300c03564bc5cc22515feda75669
…
cluster: settle 1m: OK
$ chalkctl validate -c edge
router: valid for the image router-metal at ghcr.io/alice/router-metal@sha256:93ddcc5ac4a374f1cb1120327f81933fb5b26cb85266fed4d28f24f3219c6bd2 (router-metal on metal, root hash 2faab9d7e929), config fd2b84641f9949d5dcc188714e1b020e023a3e17c24f4906f9ec67468f58630b
```

The image references change no root hash, so neither cluster reboots. The router accepts chalkd
on its new address only once the delivery is in, so deliver its config over the old address, on
trial, and confirm the trial over the new one:

```console
$ chalkctl config apply router -c edge --address 192.168.246.2 --try 5m --no-confirm
…
router runs config fd2b84641f9949d5dcc188714e1b020e023a3e17c24f4906f9ec67468f58630b on trial; it rolls back to config 183a347473c336f7cd7f65e1ddd53ddfd7c310652265397ff1a7e9808a3b7ef7 by itself unless confirmed within 5m0s
…
$ chalkctl config confirm router -c edge
router: waiting for a new connection and the node's health to confirm config fd2b84641f9949d5dcc188714e1b020e023a3e17c24f4906f9ec67468f58630b
router keeps config fd2b84641f9949d5dcc188714e1b020e023a3e17c24f4906f9ec67468f58630b: the trial is confirmed
```

When the confirmation cannot reach `fdc8:a1b2:c3d4:1::1`, the router rolls back after five
minutes; run `config apply` again with `--address`.

## Install the controller

The controller's release publishes `install.yaml`, which installs the controller in the namespace
`chalkos-system` and names its image by tag and digest;
[Install in an air gap](https://controller.chalkos.dev/get-started/install/#install-in-an-air-gap)
installs it with Helm instead. Download it, list its image and busybox, which the checks below
run, in `controller-refs.txt`, and copy them into `images/containers/`:

```sh
curl -fsSLO https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.9.1/install.yaml
yq 'select(.kind == "Deployment") | .spec.template.spec.containers[].image' install.yaml >controller-refs.txt
echo docker.io/library/busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec >>controller-refs.txt
chalkbuild copy --refs controller-refs.txt --to images/containers
```

```text
copied ghcr.io/chalkos-dev/chalkos-controller:v0.9.1@sha256:7b06fc9d2fa931867a72b34b07e39c5bb0c1219dd5ebaead380daa637cb0346f to images/containers
copied docker.io/library/busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec to images/containers
```

Then push them to every control plane with `admin.json`, as the air-gapped lab pushed the
cluster's images:

```sh
chalkbuild copy --from images/containers --refs controller-refs.txt --client-file admin.json \
  --to '[fdc8:a1b2:c3d4:ff::11]:5000' --to '[fdc8:a1b2:c3d4:ff::12]:5000' --to '[fdc8:a1b2:c3d4:ff::13]:5000'
```

`admin.json` expires 8 hours after
[Push the OS images to the cluster registry](#push-the-os-images-to-the-cluster-registry) wrote
it; write it again with the same command when it has. `chalkctl k8s registry-list -c lab` then lists the controller's image on every node:

```console
$ chalkctl k8s registry-list -c lab | grep -E 'NODE|chalkos-controller|busybox'
NODE             REPOSITORY                                       TAG                  DIGEST
node1            docker.io/library/busybox                        1.37                 sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
node1            ghcr.io/chalkos-dev/chalkos-controller           v0.9.1               sha256:7b06fc9d2fa931867a72b34b07e39c5bb0c1219dd5ebaead380daa637cb0346f
…
```

Apply `install.yaml`. containerd mirrors `ghcr.io` to the cluster registry, so the pod pulls the
image by its digest from there:

```console
$ kubectl apply -f install.yaml
namespace/chalkos-system created
customresourcedefinition.apiextensions.k8s.io/clusters.fleet.chalkos.dev created
…
deployment.apps/chalkos-controller created
…
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
$ kubectl -n chalkos-system get pods -o wide
NAME                                  READY   STATUS    RESTARTS   AGE   IP                 NODE    NOMINATED NODE   READINESS GATES
chalkos-controller-76f854b469-rrmq2   1/1     Running   0          12s   fd00:10:244:3::2   node3   <none>           <none>
```

Create the namespace that will hold the clusters' objects:

```sh
kubectl create namespace chalkos
```

## Check the path from a pod

Before the import, check that a pod reaches chalkd on the router and each node. busybox's `wget`
starts a TLS handshake, and chalkd's refusal shows that its answer came back:

```console
$ for address in fdc8:a1b2:c3d4:1::1 fdc8:a1b2:c3d4:ff::11 fdc8:a1b2:c3d4:ff::12 fdc8:a1b2:c3d4:ff::13; do
    echo "$address:"
    kubectl -n chalkos run probe --quiet --rm -i --restart=Never \
      --image=docker.io/library/busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec -- \
      wget -T 5 --no-check-certificate -O /dev/null "https://[$address]:50000/" 2>&1 | grep -E 'TLS|timed out'
  done
fdc8:a1b2:c3d4:1::1:
wget: got bad TLS record (len:7) while expecting handshake record
…
fdc8:a1b2:c3d4:ff::13:
wget: got bad TLS record (len:7) while expecting handshake record
```

`wget: download timed out` means that the packets or the answers do not come through: check the
router's `management.interfaces` and the routes of [Networking](../how-it-works/networking.md).
`nc` is not enough of a check, because its handshake can pass while the answers take another path.

## Import the clusters

`chalkctl cluster import` creates a cluster's objects, paused, in the context and namespace of
`--to`, waits until the controller finds every node running the image and config they give it,
then unpauses the `Cluster` and records the handover in `runs/<cluster>.json`.
[Runs](https://chalkos.dev/operate/runs/#what-changes-when-the-chalkos-controller-runs-a-cluster)
lists what it creates. Import `lab` first, so that the controller works before the router depends
on it:

```console
$ chalkctl cluster import -c lab --to kubernetes://admin@lab/chalkos
read cluster lab of /home/alice/homelab/chalkos.yaml: 1 pool, 3 machines, 9 MachineConfigs, image node-metal
run record /home/alice/homelab/runs/lab.json: no unfinished run (last: deliver lab-20261210-4, Succeeded)
created in namespace chalkos of context admin@lab:
…
  MachineConfigs                 lab-cluster-cluster, lab-cluster-endpoints, lab-bgp-fabric, lab-bgp-secrets, lab-cluster-os-images, lab-cluster-air-gapped, lab-nodes-node1, lab-nodes-node2, lab-nodes-node3
  Cluster lab (paused)           1 MachinePool, 0 Machines of their own
waiting for the controller to read the nodes (timeout 10m)
…
  node1  name ✓  image 15c230ba… ✓  config b16e156b… = desired  trust 1  UpToDate
  node2  name ✓  image 15c230ba… ✓  config 7b244f61… = desired  trust 1  UpToDate
  node3  name ✓  image 15c230ba… ✓  config 47fa5f2c… = desired  trust 1  UpToDate
no drift: unpaused Cluster lab
handover: /home/alice/homelab/runs/lab.json records that the controller at kubernetes://admin@lab/chalkos runs cluster lab;
  chalkctl refuses to run it from these files
the files are as they were. The secrets file stays a copy of the secrets at store version 3: the controller
  rotates the cluster's secrets in the Secret lab-secrets from now on
/home/alice/homelab/runs/lab.outputs.json tracks 1 output (k8s/kubeconfig); the controller does not know them: refresh them with chalkctl after a rotation, or run them as Operations
$ chalkctl cluster import -c edge --to kubernetes://admin@lab/chalkos
read cluster edge of /home/alice/homelab/chalkos.yaml: 1 pool, 1 machine, 3 MachineConfigs, image router-metal
…
  router  name ✓  image 2faab9d7… ✓  config fd2b8464… = desired  trust 1  UpToDate
no drift: unpaused Cluster edge
…
```

Both clusters and their machines show in the namespace:

```console
$ kubectl -n chalkos get clusters,machines
NAME                             FLAVOR   READY   PAUSED   RUN   AGE
cluster.fleet.chalkos.dev/edge   router   True    false          4s
cluster.fleet.chalkos.dev/lab    k8s      True    false          7s

NAME                               CLUSTER   POOL   ADDRESS                 PHASE     UP-TO-DATE   AGE
machine.fleet.chalkos.dev/node1    lab       lab    fdc8:a1b2:c3d4:ff::11   Running   True         7s
machine.fleet.chalkos.dev/node2    lab       lab    fdc8:a1b2:c3d4:ff::12   Running   True         7s
machine.fleet.chalkos.dev/node3    lab       lab    fdc8:a1b2:c3d4:ff::13   Running   True         7s
machine.fleet.chalkos.dev/router   edge      edge   fdc8:a1b2:c3d4:1::1     Running   True         4s
```

When a node is not read within ten minutes, see [The import times out](#the-import-times-out).
From now on chalkctl refuses to change either cluster from the files; commands that only read
them, such as `status`, warn and go on:

```console
$ chalkctl config apply -c edge
chalkctl: warning: cluster edge is run by the chalkos controller at kubernetes://admin@lab/chalkos; these files and the secrets file are a copy as of the import
chalkctl: cluster edge is run by the chalkos controller at kubernetes://admin@lab/chalkos since 2026-12-10 22:32 (chalkctl cluster import). Change its objects there, or bring it back with chalkctl cluster export. To act anyway, as when that cluster is down, pass --take-over
```

## Turn the NAT64 on through the controller

The router runs without its NAT64, so a pod reaches nothing outside the lab:

```console
$ kubectl -n chalkos run before --quiet --rm -i --restart=Never \
    --image=docker.io/library/busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec -- \
    wget -T 10 -O /dev/null http://[64:ff9b::101:101]/
Connecting to [64:ff9b::101:101] ([64:ff9b::101:101]:80)
wget: can't connect to remote host: Network is unreachable
```

The import turned each file of `edge` into a `MachineConfig`, which the `Cluster` names in
`configs`:

```console
$ kubectl -n chalkos get cluster edge -o yaml | yq .spec.configs
- name: edge-router-router
- name: edge-router-secrets
- name: edge-router-os-images
```

The NAT64 lives in `router/nat64.yaml`, which the air-gapped lab left out. Write a
`MachineConfig` with its document, under the name the import would give that file:

```yaml title="edge-nat64.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: edge-router-nat64, namespace: chalkos}
spec:
  documents:
    - apiVersion: router.chalkos.dev/v1alpha1
      kind: NAT64
      metadata: {name: nat64}
      spec: {prefix: "64:ff9b::/96"}
```

Create it, and add it to the `Cluster`'s `configs`:

```console
$ kubectl apply -f edge-nat64.yaml
machineconfig.fleet.chalkos.dev/edge-router-nat64 created
$ kubectl -n chalkos patch cluster edge --type json \
    -p '[{"op": "add", "path": "/spec/configs/-", "value": {"name": "edge-router-nat64"}}]'
cluster.fleet.chalkos.dev/edge patched
```

The change starts a run at once. Watch it in a second terminal:

```console
$ kubectl -n chalkos get cluster edge -w
NAME   FLAVOR   READY   PAUSED   RUN       AGE
edge   router   True    false              26s
edge   router   True    false    Running   27s
```

The watch can end with `http2: client connection lost`, as
[A watch ends](#a-watch-ends-with-client-connection-lost) explains. The run delivers the config on
trial, as `chalkctl config apply --try` does, and confirms it once the router answers with its
health:

```console
$ kubectl -n chalkos get cluster edge
NAME   FLAVOR   READY   PAUSED   RUN         AGE
edge   router   True    false    Succeeded   10m
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/edge
LAST SEEN   TYPE     REASON         OBJECT         MESSAGE
10m         Normal   RunStarted     Cluster/edge   deliver of 1 nodes
9m10s       Normal   RunSucceeded   Cluster/edge   run edge-20261210-3 succeeded
$ kubectl -n chalkos-system logs deploy/chalkos-controller | grep chalkos/edge | jq -r '[.ts, .msg] | @tsv'
2026-12-10T21:33:07Z	router accepted fence edge/2 from chalkctl/alice@workstation#7f28 at 21:31:48; this run takes edge/3
…
2026-12-10T21:33:38Z	router: config 1 added, 0 removed, 0 changed
2026-12-10T21:33:39Z	router runs config bb431927d4e9ad894e8ae6211bb51e4f408a82a96c97cbeabb1c55165fbef4f6 on trial; it rolls back to config fd2b84641f9949d5dcc188714e1b020e023a3e17c24f4906f9ec67468f58630b by itself unless confirmed within 10m0s
2026-12-10T21:33:39Z	router keeps config bb431927d4e9ad894e8ae6211bb51e4f408a82a96c97cbeabb1c55165fbef4f6: the trial is confirmed
2026-12-10T21:34:18Z	cluster: settle 30s: OK
```

`kubectl -n chalkos get cluster edge -o yaml | yq .status.run` holds the run's record, as
`runs/` does for chalkctl. The pods now reach the internet; the `403 Forbidden` is the answer of
`1.1.1.1` to a request without a name:

```console
$ kubectl -n chalkos run after --quiet --rm -i --restart=Never \
    --image=docker.io/library/busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec -- \
    wget -T 10 -S -O /dev/null http://[64:ff9b::101:101]/ 2>&1 | head -2
Connecting to [64:ff9b::101:101] ([64:ff9b::101:101]:80)
  HTTP/1.1 403 Forbidden
$ chalkctl status router -c edge | sed -n '/^nat64/,/^certificates/p'
chalkctl: warning: cluster edge is run by the chalkos controller at kubernetes://admin@lab/chalkos; these files and the secrets file are a copy as of the import
nat64:
  NAME   SESSIONS  BINDINGS  TCP   UDP   ICMP
  nat64  1         1         4535  4535  4535
certificates:
```

Other changes go the same way, with `kubectl -n chalkos edit machineconfig <name>`. The files in
`homelab` do not follow: `chalkos.yaml` still leaves `router/nat64.yaml` out until
[Go back to chalkctl](#go-back-to-chalkctl) writes the objects back into files.

## Upgrade through the controller

An upgrade is a new digest in the `Cluster`'s `spec.images`, which the controller rolls out as
`chalkctl upgrade` does.

### Build and push new images

New images come from a newer chalkos-k8s release, as
[Change things later](home-lab.md#change-things-later) builds them, or from a change of your own.
Here a module that adds a file to `/etc` in every image stands in for such a change:

```diff title="flake.nix"
       images = chalkos.lib.mkImages {
         # The commit the images are built from, which chalkctl shows beside an image's root hash.
         revision = self.rev or self.dirtyRev or null;
+        # A module that every image of the lab gets: a stand-in for a change that alters the
+        # images, such as a newer chalkos-k8s release.
+        modules = [ { environment.etc."homelab-release".text = "2\n"; } ];
```

A new commit alone changes no root hash, since the revision goes into the image's metadata. Build
both images, write their layouts, and push them under a new tag with a new `admin.json`, since the
first one expired after 8 hours:

```console
$ git commit -am "images: release 2"
$ nix build .#router-metal -o images/router-metal
$ nix build .#node-metal -o images/node-metal
$ jq -r .rootHash images/router-metal/metadata.json images/node-metal/metadata.json
e3741dc79761506369012f6da48196ef4624c9ead6fbeb983db90473b324c4a8
96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2
$ chalkbuild oci images/router-metal images/oci/router-metal-2
wrote images/oci/router-metal-2, manifest sha256:bdde3785657e086cb2f140fecd0564ba4ac5806d916164c25eee6851cf1217c8
$ chalkbuild oci images/node-metal images/oci/node-metal-2
wrote images/oci/node-metal-2, manifest sha256:686980e907976189039801cac58028ac5c00bd67463c7a8c946318090588708e
$ chalkctl client new -c lab --name push --role admin --ttl 8h --out admin.json --overwrite
wrote admin.json for push with the admin role; its certificate expires on 2026-12-11
$ for image in router-metal node-metal; do
    for endpoint in fdc8:a1b2:c3d4:ff::11 fdc8:a1b2:c3d4:ff::12 fdc8:a1b2:c3d4:ff::13; do
      chalkbuild push --client-file admin.json images/oci/$image-2 "[$endpoint]:5000/ghcr.io/alice/$image:2"
    done
  done
[fdc8:a1b2:c3d4:ff::11]:5000/ghcr.io/alice/router-metal@sha256:bdde3785657e086cb2f140fecd0564ba4ac5806d916164c25eee6851cf1217c8
…
[fdc8:a1b2:c3d4:ff::13]:5000/ghcr.io/alice/node-metal@sha256:686980e907976189039801cac58028ac5c00bd67463c7a8c946318090588708e
```

### Upgrade the nodes

Put the node image's new digest into the `Cluster` `lab`:

```console
$ kubectl -n chalkos patch cluster lab --type merge \
    -p '{"spec": {"images": {"node-metal": {"source": {"oci": "ghcr.io/alice/node-metal@sha256:686980e907976189039801cac58028ac5c00bd67463c7a8c946318090588708e"}}}}}'
cluster.fleet.chalkos.dev/lab patched
```

`kubectl -n chalkos get machines -w` shows each node turn `Updating` in its turn. The API server
stays up throughout, since two etcd members are enough and the VIP moves before a node reboots;
polled once a second from the workstation, `/readyz` failed once in 13 minutes, when the VIP moved.
When the drain evicts the controller's own pod, the run stops at a safe point, and the new pod on
another node takes the leader lease and resumes it. The events show that with node3's drain:

```console
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/lab
LAST SEEN   TYPE     REASON         OBJECT        MESSAGE
20m         Normal   RunStarted     Cluster/lab   upgrade of 3 nodes
12m         Normal   RunStopped     Cluster/lab   run lab-20261210-5 stopped at a safe point (requested)
12m         Normal   RunResumed     Cluster/lab   resuming run lab-20261210-5 (upgrade) of 3 nodes, 2 done
7m46s       Normal   RunSucceeded   Cluster/lab   run lab-20261210-5 succeeded
$ kubectl -n chalkos-system logs deploy/chalkos-controller | grep -E 'lease|chalkos/lab' | jq -r '[.ts, .msg] | @tsv'
2026-12-10T21:55:39Z	Successfully acquired lease
…
2026-12-10T21:55:43Z	node1: finished before the run was resumed; settled around only if changed again
…
2026-12-10T21:56:54Z	node3: beforeReboot action drain on node1: OK "cordoned, evicted 1 pod, kept 6"
2026-12-10T21:56:54Z	node3: rebooting into 96ce47af774b (892dd382e1c3-dirty)
…
2026-12-10T21:58:52Z	node3: runs 96ce47af774b (892dd382e1c3-dirty), found healthy
…
2026-12-10T22:00:01Z	upgraded 3 nodes to 96ce47af774b (892dd382e1c3-dirty)
$ kubectl -n chalkos get machines -o custom-columns=NAME:.metadata.name,PHASE:.status.phase,ROOT:.status.os.rootHash,DESIRED:.status.os.desiredRootHash
NAME     PHASE     ROOT                                                               DESIRED
node1    Running   96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2   96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2
node2    Running   96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2   96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2
node3    Running   96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2   96ce47af774b9addc34652309187dec833f48ea16a9ae04d0e4195aaf5a2eaf2
router   Running   2faab9d7e929a183f41360fe35fb92bc3e45f6ed89951a0647468e7b37325c9e   2faab9d7e929a183f41360fe35fb92bc3e45f6ed89951a0647468e7b37325c9e
```

### Upgrade the router

Upgrade the router after the nodes, in a run of its own. Put its new digest into the `Cluster`
`edge`:

```console
$ kubectl -n chalkos patch cluster edge --type merge \
    -p '{"spec": {"images": {"router-metal": {"source": {"oci": "ghcr.io/alice/router-metal@sha256:bdde3785657e086cb2f140fecd0564ba4ac5806d916164c25eee6851cf1217c8"}}}}}'
cluster.fleet.chalkos.dev/edge patched
```

No run starts: the router flavor refuses to reboot the only router without leave, as
`chalkctl upgrade` does without `--allow-disruption`. The `Progressing` condition says so:

```console
$ kubectl -n chalkos get cluster edge -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}{"\n"}'
the run failed to start: no other router carries the routes while router reboots; set spec.rollout.allowDisruption on the Cluster, and on a MachinePool of the nodes that sets a rollout, to go ahead; the controller tries again at 2026-12-10T22:13:05Z, or once the Cluster's spec changes
```

While the router reboots, the nodes lose each other, so etcd loses its quorum and the API server,
the controller's own, stops answering. Allow the disruption:

```console
$ kubectl -n chalkos patch cluster edge --type merge -p '{"spec": {"rollout": {"allowDisruption": true}}}'
cluster.fleet.chalkos.dev/edge patched
```

The change starts the run at once. What happened here:

| Time (UTC) | What happened |
| --- | --- |
| 22:08:14 | The run starts. |
| 22:08:49 | The router has installed the image, announces a graceful shutdown of its BGP sessions, and reboots. |
| 22:08:54 | node1's API server stops answering, as seen from a pod on node1. |
| 22:09:01 | The controller cannot renew its leader lease, and its process exits. The kubelet restarts it in place. |
| 22:09:22 | The API server answers again: about 30 seconds without it inside the lab, 40 from the workstation. |
| 22:09:41 | The restarted controller takes the leader lease and resumes the run. |
| 22:10:13 | The router runs the new image with its six BGP sessions up. |
| 22:10:54 | The run succeeds, after its settle. |

```console
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/edge
LAST SEEN   TYPE      REASON         OBJECT         MESSAGE
…
2m55s       Normal    RunStarted     Cluster/edge   upgrade of 1 nodes
86s         Normal    RunResumed     Cluster/edge   resuming run edge-20261210-4 (upgrade) of 1 node, 0 done
14s         Normal    RunSucceeded   Cluster/edge   run edge-20261210-4 succeeded
$ kubectl -n chalkos-system get pods -o wide
NAME                                  READY   STATUS    RESTARTS       AGE   IP                 NODE    NOMINATED NODE   READINESS GATES
chalkos-controller-76f854b469-wld22   1/1     Running   1 (2m8s ago)   15m   fd00:10:244:1::a   node2   <none>           <none>
```

`allowDisruption` stays set, so the next upgrade of the router starts at once. To have the
controller ask again, remove it:

```sh
kubectl -n chalkos patch cluster edge --type json -p '[{"op": "remove", "path": "/spec/rollout"}]'
```

### What depends on what

The lab runs the controller that manages it:

- Keep three control planes. With one, its upgrade stops the API server and the controller, and
  nothing in the lab helps a node that does not come back.
- Name the images by digest, so that every upgrade is one you start.
- Upgrade the router in a step of its own. It reads its image from the lab's registry, and the lab
  stops while it reboots.
- Keep `wan` in the router's management interfaces, the tunnel working, and current copies of the
  secrets files: [Break glass](#break-glass).

## Break glass

When the lab is down, so are the controller and the `Secret` objects that hold the clusters'
secrets. You still reach the router and the nodes with chalkctl: the tunnel ends on the router, and
the contexts' client files stay valid.

### Keep the secrets files current

After the import, `edge.json` and `lab.json` are copies as of that day. The controller writes the
`Secret` objects when it renews or rotates something, as the `SecretsSynced` events of the
`Cluster`s show. Copy them back into the files after each such write:

```console
$ set -o pipefail; umask 077
$ for cluster in edge lab; do
    kubectl -n chalkos get secret $cluster-secrets -o jsonpath='{.data.secrets\.json}' | base64 -d > $cluster.json.new &&
      jq -e . $cluster.json.new >/dev/null && mv $cluster.json.new $cluster.json
  done
$ ls -l edge.json lab.json
-rw------- 1 alice alice 2633 Dec 10 23:11 edge.json
-rw------- 1 alice alice 7639 Dec 10 23:11 lab.json
```

A copy replaces the old file only if kubectl succeeded and the copy is valid JSON, and `umask 077`
keeps the new files at mode 0600.

### Work on the router while the lab is down

Power the three nodes off to take the lab down:

```console
$ for node in node1 node2 node3; do ./vm.sh poweroff $node; done
$ kubectl get nodes --request-timeout 10s
Unable to connect to the server: dial tcp [fdc8:a1b2:c3d4:ff::10]:6443: connect: network is unreachable
```

chalkctl still reads the router, with a warning. `CONFIG` reads `differs` because the files lack
the NAT64 that the controller added. `status router` also says it cannot read the router's image,
which lives in the lab's registry.

```console
$ chalkctl status -c edge
chalkctl: warning: cluster edge is run by the chalkos controller at kubernetes://admin@lab/chalkos; these files and the secrets file are a copy as of the import
CLUSTER  FLAVOR  NODE    IMAGE                              BOOT     CONFIG   FENCE   PROBLEMS
edge     router  router  e3741dc79761 (892dd382e1c3-dirty)  healthy  differs  edge/5  1
```

A command that changes the router needs `--take-over`. The controller is not told, so when its
API server answers, pause the `Cluster` first, as
[Working on a cluster with chalkctl](https://controller.chalkos.dev/concepts/pause/#working-on-a-cluster-with-chalkctl)
describes. Reboot the router:

```console
$ chalkctl node reboot router -c edge --take-over --allow-disruption
chalkctl: --take-over: running cluster edge although the chalkos controller at kubernetes://admin@lab/chalkos runs it; the controller is not told, so pause its Cluster first when its API server answers
router: beforeReboot gate peer-carries: disruptive, allowed: "no other router carries the routes while router reboots"
…
chalkctl: router accepted fence edge/5 from controller/chalkos-controller-76f854b469-wld22 at 22:09:42; this run takes edge/6
…
router: runs e3741dc79761 (892dd382e1c3-dirty), found healthy
…
```

Do not deliver the router's config from these files with `--take-over`: they lack the NAT64, so
the delivery would remove it. Write a change into the `MachineConfig`s too, or the controller
undoes it once it runs again. Start the nodes again:

```sh
for node in node1 node2 node3; do ./vm.sh start $node; done
```

The API server answered 35 seconds after the start here, and the controller took its lease about a
minute later. It found every node as its objects want it, and started no run:

```console
$ kubectl -n chalkos get cluster edge -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}{"\n"}'
every node the controller reaches runs its desired image and config
```

When chalkctl changed the secrets file during the outage, as a certificate renewal does, write it
back into the `Secret` before you unpause, as the same page shows.

## Go back to chalkctl

`chalkctl cluster export` pauses the `Cluster`, waits until no run is active, and releases it, so
that deleting the objects later removes no node. Then it writes the cluster's files into a new
directory. `--plaintext` writes the secrets unencrypted, as the lab keeps its files:

```console
$ chalkctl cluster export -c edge --from kubernetes://admin@lab/chalkos --out edge-files --plaintext
paused Cluster edge; no run is active (last: upgrade edge-20261210-4, Succeeded)
released Cluster edge: the controller no longer reads its nodes or removes them
wrote edge-files/chalkos.yaml    Cluster edge, MachinePool edge (1 inline machine), 4 MachineConfigs
…
image router-metal: ghcr.io/alice/router-metal@sha256:bdde3785657e086cb2f140fecd0564ba4ac5806d916164c25eee6851cf1217c8 (the digest the controller pinned)
warning: edge-files/edge.json and edge-files/values.json hold the cluster's secrets unencrypted; protect them by other means, for example keep them out of version control with a .gitignore entry
the objects stay in namespace chalkos of context admin@lab, released. Delete them with:
  kubectl --context admin@lab -n chalkos delete cluster/edge machinepool/edge machineconfig/edge-router-nat64 machineconfig/edge-router-os-images machineconfig/edge-router-router machineconfig/edge-router-secrets secret/edge-router-secrets-values secret/edge-secrets
$ chalkctl cluster export -c lab --from kubernetes://admin@lab/chalkos --out lab-files --plaintext
paused Cluster lab; no run is active (last: upgrade lab-20261210-5, Succeeded)
released Cluster lab: the controller no longer reads its nodes or removes them
wrote lab-files/chalkos.yaml   Cluster lab, MachinePool lab (3 inline machines), 9 MachineConfigs
…
```

`edge-files/chalkos.yaml` holds the `Cluster`, its pool, and one `MachineConfig` per file. The
`Cluster` names the NAT64's `MachineConfig` and keeps `rollout.allowDisruption`:

```yaml title="edge-files/chalkos.yaml"
…
kind: Cluster
metadata:
  name: edge
spec:
  configs:
    - name: edge-router-router
    - name: edge-router-secrets
    - name: edge-router-os-images
    - name: edge-router-nat64
  flavor: router
  images:
    router-metal:
      source:
        oci: ghcr.io/alice/router-metal@sha256:bdde3785657e086cb2f140fecd0564ba4ac5806d916164c25eee6851cf1217c8
  rollout:
    allowDisruption: true
  secrets:
    file:
      path: edge.json
…
```

The example's `.gitignore` keeps `edge.json`, `lab.json` and `runs/` out of git in any directory.
Add the values files:

```sh
echo values.json >> .gitignore
```

Point the contexts at the new directories, and check that the files give every node the config it
runs:

```console
$ chalkctl context set edge --file edge-files
context edge: cluster edge of /home/alice/homelab/edge-files
$ chalkctl context set lab --file lab-files
context lab: cluster lab of /home/alice/homelab/lab-files
$ chalkctl status --context edge
CLUSTER  FLAVOR  NODE    IMAGE                              BOOT     CONFIG          FENCE   PROBLEMS
edge     router  router  e3741dc79761 (892dd382e1c3-dirty)  healthy  cluster files'  edge/6  0
$ chalkctl config apply router --context edge --dry-run
router: config unchanged
…
$ chalkctl config apply node1 node2 node3 --context lab --dry-run | grep unchanged
node1: config unchanged
node2: config unchanged
node3: config unchanged
```

In `homelab`, `chalkos.yaml` wins over the current context, and its `runs/` still record the
handover, so name the context with `--context` there, or run chalkctl in `edge-files` or
`lab-files`.
`chalkctl k8s kubeconfig --context lab --overwrite` writes a new kubeconfig.

Delete the released objects with the commands that export printed, then the namespace and the
controller:

```console
$ kubectl --context admin@lab -n chalkos delete cluster/edge machinepool/edge machineconfig/edge-router-nat64 machineconfig/edge-router-os-images machineconfig/edge-router-router machineconfig/edge-router-secrets secret/edge-router-secrets-values secret/edge-secrets
cluster.fleet.chalkos.dev "edge" deleted from chalkos namespace
…
$ kubectl --context admin@lab -n chalkos delete cluster/lab machinepool/lab machineconfig/lab-bgp-fabric machineconfig/lab-bgp-secrets machineconfig/lab-cluster-air-gapped machineconfig/lab-cluster-cluster machineconfig/lab-cluster-endpoints machineconfig/lab-cluster-os-images machineconfig/lab-nodes-node1 machineconfig/lab-nodes-node2 machineconfig/lab-nodes-node3 secret/lab-bgp-secrets-values secret/lab-secrets
cluster.fleet.chalkos.dev "lab" deleted from chalkos namespace
…
$ kubectl delete namespace chalkos
namespace "chalkos" deleted
$ kubectl delete -f install.yaml
namespace "chalkos-system" deleted
customresourcedefinition.apiextensions.k8s.io "clusters.fleet.chalkos.dev" deleted
…
```

To hand a cluster back to the controller instead, remove the annotation
`fleet.chalkos.dev/release` from its `Cluster` and unpause it, or import the exported files again
with `chalkctl cluster import -f edge-files --to kubernetes://admin@lab/chalkos`.

## Troubleshooting

### The import times out

After ten minutes, import deletes what it created and names the nodes the controller did not
read; the nodes, the files and the run record stay as they were. Run [Check the path from a pod](#check-the-path-from-a-pod)
for each node it names, and read the `Machine`'s `Ready` condition:

```sh
kubectl -n chalkos get machine node1 -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}{"\n"}'
```

### A run does not start

The `Cluster`'s `Progressing` condition says why, and when the controller tries again.
[Runs](https://controller.chalkos.dev/concepts/runs/) lists the reasons.

### A watch ends with `client connection lost`

The workstation reaches the API server through the router, so a change of the router's WireGuard
config or its reboot ends `kubectl get -w`. Start the watch again; the run goes on inside the lab.

## What next

- [chalkos controller](https://controller.chalkos.dev/) explains
  [runs](https://controller.chalkos.dev/concepts/runs/),
  [the Lease](https://controller.chalkos.dev/concepts/lease/) and
  [pausing a cluster](https://controller.chalkos.dev/concepts/pause/).
- [Move a cluster between chalkctl and the controller](https://chalkos.dev/operate/runs/#what-changes-when-the-chalkos-controller-runs-a-cluster)
  describes import, export and `--take-over` for any cluster.
- [Run a chalkos-k8s cluster on KubeVirt](kubevirt.md) has the controller create a cluster's
  machines too.
