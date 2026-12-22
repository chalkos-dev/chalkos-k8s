# The k8s flavor's hook program. chalkd runs it in a transient unit for each call.
{ callPackage }:
(callPackage ./chalkos-k8s.nix { }).overrideAttrs (old: {
  pname = "chalkos-k8s-hooks";
  subPackages = [ "cmd/chalkos-k8s-hooks" ];
  meta = old.meta // {
    mainProgram = "chalkos-k8s-hooks";
  };
})
