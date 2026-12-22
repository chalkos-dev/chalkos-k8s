# The flavor's features. The option chalkos.k8s.<feature>.enable turns each one on or off:
#
# - registry.nix: the cluster registry,
# - bgp.nix: BGP with chalkos-router's FRR,
# - ceph.nix, kubevirt.nix and longhorn.nix: the host's part of these storage and VM add-ons,
# - nvidia.nix: NVIDIA's GPUs.
#
# kernel.nix adds the kernel module groups for every Kubernetes image and for the features. host.nix
# makes the links below /usr for the features' host tools.
{
  imports = [
    ./kernel.nix
    ./host.nix
    ./registry.nix
    ./bgp.nix
    ./ceph.nix
    ./kubevirt.nix
    ./longhorn.nix
    ./nvidia.nix
  ];
}
