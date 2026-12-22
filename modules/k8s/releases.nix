# The Kubernetes releases that kubelet.nix builds a kubelet from: the three newest minors, which is
# Kubernetes's support window. chalkos-k8s builds an image of each. A minor is pinned to a patch
# release and the hash of its source, independently of the release in nixpkgs.
#
# After a change of a version, `nix run .#update-pins` sets the hashes and `nix build
# .#kubelet-releases` builds all kubelets. Keep the newest minor first: Renovate's configuration
# relies on that order.
{
  "1.37" = {
    version = "1.37.3";
    hash = "sha256-XVsl1qAY7OGQUwvTVE5R8GkcucdAKANoJ293khEB/ow=";
  };
  "1.36" = {
    version = "1.36.7";
    hash = "sha256-eWoxr39jbYdfmXwWIHJ3NpUtJlZZkjECYnv8yc1NtHo=";
  };
  "1.35" = {
    version = "1.35.11";
    hash = "sha256-1/6ubbN06UoIfeGojiH9P21miFtYqpOAolRCFW9lNLs=";
  };
}
