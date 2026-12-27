# Contributing to chalkos-k8s

chalkos-k8s takes changes as pull requests against `main`. It follows chalkos's conventions, which
[chalkos's contributing guide](https://github.com/chalkos-dev/chalkos/blob/main/CONTRIBUTING.md)
and its [Contribute](https://chalkos.dev/contribute/) pages describe in more detail.

## Set up

Use x86-64 Linux with Nix and flakes enabled. The Go tests create user and network
namespaces, so the host must allow unprivileged user namespaces. The development shell
provides Go, `ip` and `nft`. The VM and end-to-end checks also need a builder with access
to `/dev/kvm`.

```sh
git clone https://github.com/chalkos-dev/chalkos-k8s
cd chalkos-k8s
nix develop
```

## Run the tests

```sh
go test ./...
go vet ./...
nix flake check --print-build-logs
```

The flake checks include Go tests and vet, the newest minor's KVM image tests, schema
fixtures, feature and template evaluation, the units' sandboxes, strict docs, lint and the CI
matrix. To test workflow selection alone, run
`nix build --no-link .#checks.x86_64-linux.ci-matrix`.

A systemd unit in `modules/` needs a `CapabilityBoundingSet`, as `chalkosLib.sandbox.hardened`
sets one, or an entry with its reason in `nix/checks/hardening.nix`. That check does not show that
the unit works in its sandbox, so run the end-to-end check that starts it as well.

`nix flake check` only evaluates the arm64 images. On an arm64 builder, this builds those of the
newest minor and verifies their disks, tests and OCI layouts. No test boots them:

```sh
nix build --no-link --print-build-logs .#checks.aarch64-linux.arm64-images
```

The following checks boot VMs separately. For example, run
`nix build --no-link --print-build-logs .#vmChecks.node` locally or add `vm:node` to a PR.

| Nix target | PR label | Coverage |
| --- | --- | --- |
| `.#vmChecks.node` | `vm:node` | Bootstrap retried after a failure, kubelet registration, a missing static pod, the restarts after a flag change, and etcd recovered after it lost its quorum, also when the agent dies in the middle |
| `.#vmChecks.bgp` | `vm:bgp` | BGP session, route installation and withdrawal |
| `.#vmChecks.registry` | `vm:registry` | Registry authentication and permissions, containerd pulls over TLS |
| `.#e2e.cluster` | `e2e:cluster` | Cluster setup, changed Addon documents and control-plane flags, rotation, a worker out of its cluster, and worker removal |
| `.#e2e.reboot` | `e2e:reboot` | Worker and control plane reboots |
| `.#e2e.bgp` | `e2e:bgp` | Kubernetes node and router peering, and a healthy boot without a cluster |
| `.#e2e.ha` | `e2e:ha` | Three control planes, VIP handoff, rotation, reboots and removal |
| `.#e2e.etcd-recover` | `e2e:etcd-recover` | Two of three control planes lost, etcd recovered on the last one, and the others reinstalled |
| `.#e2e.kube-proxy` | `e2e:kube-proxy` | Switch of a running cluster to images without kube-proxy |

The `vm` label selects all three dedicated VM checks. The `e2e` label selects all
end-to-end checks except those marked `nightlyOnly` (currently HA, etcd-recover and
kube-proxy). It also runs the separate Docker container test. Use `e2e:container` for just
that test. Label selections combine, so adding `e2e:ha` alongside `e2e` includes HA.

## Commit

Format the code with `gofmt -l -w cmd pkg` and `nix fmt` before you commit. Commits follow
[Conventional Commits](https://www.conventionalcommits.org/): a type, an optional scope and a
summary in the imperative, such as `feat(cni): flannel as the CNI`. The body, when there is
one, says what changed and why.

Sign off every commit with `git commit -s`. The sign-off adds the trailer
`Signed-off-by: Your Name <you@example.com>`, which must match the commit's author. With it you
certify the [Developer Certificate of Origin](https://developercertificate.org/): you wrote the
change, or have the right to submit it under the project's licence, and you agree that it and
your sign-off are kept in the project's public record. The sign-off is the only trailer a commit
carries, so leave out `Co-Authored-By` and the like. To sign off the commits of a branch after
the fact, run `git rebase --signoff origin/main` and force-push.

Sign every commit too, with a GPG or SSH key that your GitHub account lists as a signing key:
`main` takes a pull request only when GitHub shows each of its commits as verified. For an SSH
key:

```sh
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519.pub
git config --global commit.gpgsign true
```

You may write a change with the help of an AI tool. The person who signs it off answers for it:
they have read and understood it, and they certify its origin like that of any other change.

A change carries its tests, golden files and the documentation it affects.

## Open a pull request

Every change reaches `main` through a pull request, which a squash merge puts on `main` as one
commit, with the template's checklist filled in. The pull request's title becomes that commit's
subject, and release-please writes the changelog from it, so the title is a Conventional Commit
too. CI checks the title and every commit's sign-off and runs `nix flake check` on every pull
request. Adding a [test label](#run-the-tests) starts a new run.

Every pull request that is not a draft also runs `nix run .#govulncheck`, which checks the Go code
against the Go vulnerability database and fails when the code calls a function with a known
vulnerability. Run it the same way before you push a dependency change. On the same pull requests,
the job `arm64` [builds the arm64 images](#run-the-tests) on an arm64 runner. The release pull
request also runs `release-pr`, as [Release](#release) describes.

A push to `main` runs `nix flake check`, govulncheck, the container test and `arm64`. The nightly
workflow runs daily at 02:17 UTC or on manual dispatch. It adds every VM and end-to-end check
exported by the flake, including HA, each in a separate job. A failure opens the issue labelled
`ci-failure`, or comments on the open one. The nightly run also scans the x86-64 release images'
packages with vulnix and opens an issue labelled `security` for a CVE with a CVSS v3 score of 7 or
more. Matches that do not apply go in `.github/vulnix-whitelist.toml` with their reason, or in
chalkos's whitelist when the package comes from chalkos.

## Dependencies

chalkos-k8s is pinned to a chalkos release and a chalkos-router release. For each, go.mod
requires it and a flake input names its tag, and the two move together. When chalkos or
chalkos-router publishes a release, its release workflow sends the repository dispatch
`upstream-release` here. The workflow `.github/workflows/bump-upstream.yml` then runs
`.github/scripts/bump-upstream.sh`, which moves go.mod, go.sum, the flake input, `flake.lock` and
the vendor hash to the release. When a chalkos-router release requires a newer chalkos, the
script moves the `chalkos` input to the version go.mod then requires, too. The workflow opens
the pull request `deps: update <dependency> to <tag>` from the branch
`deps/<dependency>-<tag>`, labelled `dependencies`, and closes the pull request of an older
release of the same dependency that is still open. A maintainer reviews and merges it. The
merge's `deps:` type makes release-please release chalkos-k8s.

The Go release comes with chalkos. The development shell and the Nix builds use the Go that the
pinned chalkos builds with, and Renovate leaves the `go` directive of go.mod alone.
`bump-upstream.sh` pins the flake input before it runs `go get`, so when a chalkos release
requires a newer Go, `go get` runs with that Go and raises the `go` directive to match. Do not
raise the directive ahead of chalkos: the Nix builds run with `GOTOOLCHAIN=local` and fail with
`go: go.mod requires go >= 1.27.5 (running go 1.27.4; GOTOOLCHAIN=local)`.

A chalkos release reaches chalkos-k8s twice: once as its own pull request, and again once
chalkos-router has moved to it and released. When the chalkos pull request fails because
chalkos-router does not build on the new chalkos yet, close it and merge the chalkos-router
pull request that follows.

When a dispatch was lost, or to make the pull request again, start the workflow by hand. An
empty tag takes the dependency's newest release:

```sh
gh workflow run bump-upstream.yml -f dependency=chalkos-router -f tag=v0.11.1
```

To move a dependency on a branch of your own, run the script in the repository's root:

```sh
.github/scripts/bump-upstream.sh chalkos v0.32.0
```

Renovate, the Mend app, updates every other dependency each Monday, as chalkos's
[Dependencies](https://chalkos.dev/contribute/dependencies/) page describes. It leaves chalkos and
chalkos-router alone, so no second pull request competes with the workflow's. Branch protection
does not require branches to be up to date with `main`, so Renovate rebases its branches only when
they conflict with `main`.

## Release

release-please cuts the releases from the Conventional Commits on `main`. On each push to `main`,
the `release` workflow opens or updates the release pull request, as a draft, with the next version
and its changelog. To release:

1. Wait until `main` has settled: nothing more is about to merge, and the `release` workflow's run
   for `main`'s latest commit has completed and rebuilt the release pull request.
2. Tick the box "main has settled" at the end of the pull request's description, and mark the pull
   request ready for review.
3. Merge it once `result` passes. release-please then tags the release, and the same workflow run
   publishes it. It builds each image for x86-64 and arm64 on a runner of that architecture, and
   joins the two under the release's tag once every build has succeeded.

The CI job `release-pr` fails unless the box is ticked, the pull request holds one commit,
release-please's, on `main`'s latest commit, and the `release` workflow's run for that commit has
completed. Each push to `main` rebuilds the pull request and clears the box, so tick it again once
that run has completed. Do not press Update branch: its merge commit holds none of the release's
changes, and `release-pr` refuses it.

A change to the `release` workflow can be tried before it merges. A dry run on its branch builds
every image, SBOM and containerDisk of the release and publishes nothing. It does not cover the
pushes, the signatures and the job `tag`, which run only when a release is published:

```sh
gh workflow run release.yml --ref <branch>
```

## Licence

chalkos-k8s is licensed under the [Apache License 2.0](LICENSE). A contribution is licensed under
the same terms.
