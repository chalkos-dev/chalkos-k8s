# The end-to-end checks, which boot the k8s image in chalklab VMs with chalkos.lib.e2eCheck: a
# check per test, built from test/e2e with chalkos-k8s's source and vendored modules. They need KVM,
# so they are no flake checks: CI builds them as the labels of a pull request name them, and
# nix build .#e2e.cluster runs one by hand.
{
  pkgs,
  chalkos,
  chalkos-k8s,
  image,
  routerImage,
  kubernetesImages,
}:
let
  e2e =
    name: run: extraImages:
    chalkos.lib.e2eCheck {
      inherit pkgs run;
      goPackage = chalkos-k8s;
      name = "chalkos-k8s-e2e-${name}";
      images = {
        CHALKOS_K8S_IMAGE_DIR = image;
      }
      // extraImages;
      # The container images the test's registry serves, each an OCI layout by its reference.
      vars.CHALKLAB_K8S_IMAGES = "${kubernetesImages}/images.json";
      # The secrets file of the cluster net, which holds TestKubernetesBGP's router.
      vars.CHALKLAB_NET_SECRETS = "${../test/fixtures/secrets/net.json}";
      secrets = ../test/fixtures/secrets/lab.json;
      fixtures = ../test/fixtures/lab;
    };
in
{
  # A control plane and a worker: bring-up from nothing, pods across the two nodes, the status,
  # renewals, a rotation, the worker's removal and its name's revocation.
  cluster = e2e "cluster" "^TestKubernetesCluster$" { };
  # The same two nodes: bring-up, then a reboot of the worker and of the control plane.
  reboot = e2e "reboot" "^TestKubernetesReboot$" { };
  # A k8s node and a chalkos-router router: BGP and BFD between them, without a Kubernetes
  # cluster.
  bgp = e2e "bgp" "^TestKubernetesBGP$" { CHALKOS_K8S_ROUTER_IMAGE_DIR = routerImage; };
  # Three control planes behind a VIP: bring-up, a rotation of the Kubernetes CAs, then a reboot
  # of each, the VIP's holder first.
  # nightlyOnly keeps it out of a pull request's e2e label; e2e:ha still names it.
  ha = e2e "ha" "^TestKubernetesHA$" { } // {
    nightlyOnly = true;
  };
}
