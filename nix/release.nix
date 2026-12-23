# The images of a chalkos-k8s release for one system: k8s-<minor>-<platform> for each Kubernetes
# minor of releases.nix, on metal, KVM and the container platform. Each goes to its own repository
# below ghcr.io/chalkos-dev/chalkos-k8s. This adds the repository and the tag, v<version> of
# version.nix, to mkImages's result. Both are the same for every system: a release pushes each
# system's image by its digest, and the tag names an OCI image index of them.
#
# - The images record the tag and the commit's revision.
# - Their manifests record the source, the licence and the commit's time as the creation time.
# - They have no Bootstrap CA, so in maintenance mode they accept any client until installed.
# - They are unsigned for Secure Boot. Whoever enrols Secure Boot keys has to sign them.
# - A container image's layout has the runnable image and its contract. The push attaches the
#   contract as an OCI referrer.
# - A KVM image also has a containerDisk, pushed to <name>-disk with the same tag.
{
  self,
  lib,
  chalkos,
  # The system the images are built for, such as aarch64-linux.
  system,
  # The images of the flake, in the form mkImages takes.
  images,
}:
let
  version = import ../version.nix;
  tag = "v${version}";
  registry = "ghcr.io/chalkos-dev/chalkos-k8s";
  # The commit's time in RFC 3339. lastModifiedDate is YYYYMMDDHHMMSS in UTC.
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
    inherit system tag images;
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
        # The image's SPDX SBOM, named after the repository and created at the commit's time. A
        # release publishes it as <name>.spdx.json, or <name>-arm64.spdx.json for arm64.
        sbom = image.sbom.override (
          { inherit name; } // lib.optionalAttrs (self ? lastModifiedDate) { inherit created; }
        );
      }
      # The containerDisk contains the same image, so it has no SBOM of its own.
      // lib.optionalAttrs (image ? containerDisk) {
        containerDisk = image.containerDisk // {
          repository = "${registry}/${name}-disk";
          inherit tag;
        };
      }
    )
  ) images
)
