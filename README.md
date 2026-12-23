# chalkos-k8s

chalkos-k8s is the Kubernetes flavor of [chalkos](https://chalkos.dev/), which builds API-driven,
immutable Linux distributions from NixOS modules. It runs on a stock chalkd and the stock modules of
chalkos, as an out-of-tree flavor. Its kinds are in the API group `k8s.chalkos.dev/v1alpha1`, and
its images carry the flavor `k8s`. Its documentation is at
[k8s.chalkos.dev](https://k8s.chalkos.dev/), built from `docs/` with `nix build .#docs`.

## What it adds

An image whose modules list `chalkos-k8s.nixosModules.k8s` runs Kubernetes 1.35, 1.36 or 1.37 with
containerd, the kubelet and, on a control plane, etcd and the control plane's static pods. Its
nodes accept seven kinds: `Cluster`, `Node`, `Flannel`, `Addon`, `ClusterRegistry`, `BGPSpeaker`
and `BGPPeer`. chalkctl brings the cluster up, upgrades and reboots it behind etcd's quorum,
rotates its Kubernetes CAs and keys, and runs the flavor's operations as `chalkctl k8s
<operation>`. Optional parts serve container images from the control planes, announce addresses
and the VIP over BGP, and run Ceph, KubeVirt, Longhorn and NVIDIA GPUs.

## Use it

Start a lab of two QEMU virtual machines from the `lab` template, as the
[quick start](https://k8s.chalkos.dev/get-started/quick-start/) describes:

```sh
nix flake init -t github:chalkos-dev/chalkos-k8s#lab
```

The `cluster-metal` template runs three control planes on real machines, the `homelab` example a
router and three nodes on an IPv6 fabric, and the `bgp-extension` example a BGP speaker of your
own. Each release also publishes signed images, `k8s-<minor>-kvm`, `k8s-<minor>-metal` and
`k8s-<minor>-container`, to `ghcr.io/chalkos-dev/chalkos-k8s`. From v0.16.0 on, each covers x86-64
and arm64 under one tag. CI verifies the arm64 images of the newest minor, but no test boots them.

## Releases

release-please cuts the releases from the Conventional Commits on main, and `version.nix` holds the
version. Each release pushes the images to `ghcr.io/chalkos-dev/chalkos-k8s`, with a KubeVirt
containerDisk of each KVM image, and signs them with cosign. It attaches the images' SPDX SBOMs and
checksums with provenance attestations. The release notes list each image's digest, those of its
x86-64 and arm64 builds, and the `cosign verify` and `sha256sum` commands that check them.

## Build and test

```text
nix build .#k8s-1-37-kvm       # the image of Kubernetes 1.37 for KVM
nix build .#packages.aarch64-linux.k8s-1-37-kvm  # the same image for arm64, on an arm64 builder
nix build .#kubelet-1-37       # the kubelet of Kubernetes 1.37, built from source
nix flake check                # the image's tests, the Go tests and the lint
nix run .#update-pins          # after a change of releases.nix: the hashes of the releases' sources
```

`flake.nix` pins chalkos and chalkos-router, the router flavor whose FRR module chalkos-k8s's BGP
uses, each to a release. `go.mod` requires the same versions once a package of chalkos-k8s imports
them, and the `lint` check fails when they differ.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) covers the setup, the tests and the commit conventions.
Report a vulnerability as [SECURITY.md](SECURITY.md) describes.

## Licence

chalkos-k8s is licensed under the [Apache License 2.0](LICENSE). Its images also contain third-party
software, each component under its own licence; [NOTICE](NOTICE) says where to get their source.
