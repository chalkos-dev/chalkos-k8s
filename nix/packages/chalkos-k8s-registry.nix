# The cluster registry: the registry handlers of distribution with only the filesystem storage
# driver, behind the node's TLS and the roles of client certificates. It is a separate program so
# that distribution's dependencies stay out of chalkos-k8s.
{ callPackage }:
(callPackage ./chalkos-k8s.nix { }).overrideAttrs (old: {
  pname = "chalkos-k8s-registry";
  subPackages = [ "cmd/chalkos-k8s-registry" ];
  meta = old.meta // {
    mainProgram = "chalkos-k8s-registry";
  };
})
