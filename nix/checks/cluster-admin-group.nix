# The check cluster-admin-group. The operation kubeconfig issues its client certificates for a group
# that modules/k8s/operations.nix names. The add-ons bind ClusterAdminGroup of pkg/kubernetes/pki to
# the role cluster-admin. If the two differ, the API server accepts the kubeconfig's certificate but
# grants it no rights.
#
# The check only evaluates the image and builds nothing of it.
{
  pkgs,
  # The evaluated configuration of an image with the flavor.
  config,
}:
let
  inherit (pkgs) lib;
  goConstant = import ./go-constant.nix { inherit lib; };
  boundGroup = goConstant ../../pkg/kubernetes/pki/secrets.go "ClusterAdminGroup";
  issuedGroups = lib.concatMap (
    step: step.issue.subject.organizations or [ ]
  ) config.chalkos.orchestration.operations.kubeconfig.steps;
in
assert lib.assertMsg (issuedGroups == [ boundGroup ])
  "the operation kubeconfig issues certificates for the groups ${builtins.toJSON issuedGroups}, but the add-ons bind ${boundGroup} to cluster-admin";
pkgs.runCommand "chalkos-k8s-cluster-admin-group" { } "touch $out"
