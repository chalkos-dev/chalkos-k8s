# The images a release of chalkos-k8s publishes, by the name of the repository each is pushed to
# below ghcr.io/chalkos-dev/chalkos-k8s: every image of the flake, k8s-<minor>-<platform> for each
# Kubernetes minor of releases.nix, on metal, KVM and the container platform. A container image's
# layout holds its runnable image and its contract, which the push attaches to it as an OCI
# referrer. Each is mkImage's image, with its repository and tag besides: the tag is v<version> of version.nix, which the images record as their tag, with
# the commit's revision. They carry no Bootstrap CA, so in maintenance mode they accept any client
# until they are installed, and are unsigned for Secure Boot: whoever enrols Secure Boot keys signs
# them. Their manifests name chalkos-k8s's source, its licence Apache-2.0 and, as the time they were
# created, the commit's. A KVM image also carries its containerDisk, which a release pushes to
# <name>-disk, such as k8s-1-37-kvm-disk, with the same tag.
{
  self,
  lib,
  chalkos,
  # The images of the flake, as mkImages takes them.
  images,
}:
let
  version = import ../version.nix;
  tag = "v${version}";
  registry = "ghcr.io/chalkos-dev/chalkos-k8s";
  # The commit's time in RFC 3339, from lastModifiedDate, which is YYYYMMDDHHMMSS in UTC.
  created =
    let
      d = builtins.substring;
      date = self.lastModifiedDate;
    in
    "${d 0 4 date}-${d 4 2 date}-${d 6 2 date}T${d 8 2 date}:${d 10 2 date}:${d 12 2 date}Z";
  annotations = {
    "org.opencontainers.image.source" = "https://github.com/chalkos-dev/chalkos-k8s";
    "org.opencontainers.image.licenses" = "Apache-2.0";
  }
  // lib.optionalAttrs (self ? lastModifiedDate) {
    "org.opencontainers.image.created" = created;
  };
  built = chalkos.lib.mkImages {
    inherit tag images;
    revision = self.rev or self.dirtyRev or null;
    modules = [ { chalkos.imageDirectory.annotations = annotations; } ];
  };
in
lib.listToAttrs (
  map (
    { name, ... }:
    let
      image = built.${name};
    in
    lib.nameValuePair name (
      image
      // {
        repository = "${registry}/${name}";
        inherit tag;
        # Its SPDX SBOM, a release's <name>.spdx.json: the image's own, named by its repository
        # and created at the commit's time.
        sbom = image.sbom.override (
          { inherit name; } // lib.optionalAttrs (self ? lastModifiedDate) { inherit created; }
        );
      }
      # A KVM image's containerDisk goes to <name>-disk with the same tag. It holds the same
      # image, so it shares the image's SBOM.
      // lib.optionalAttrs (image ? containerDisk) {
        containerDisk = image.containerDisk // {
          repository = "${registry}/${name}-disk";
          inherit tag;
        };
      }
    )
  ) images
)
