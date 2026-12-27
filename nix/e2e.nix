# The end-to-end checks, which boot the k8s image in chalklab VMs. There is one check per test of
# test/e2e. They need KVM, so they are not part of nix flake check. CI selects them by a pull
# request's labels, and nix build .#e2e.cluster runs one by hand.
{
  pkgs,
  chalkos,
  chalkos-k8s,
  image,
  cniGateImage,
  withoutKubeProxyImage,
  nextMinorImage,
  routerImage,
  kubernetesImages,
}:
let
  e2e = e2eWithin "60m";
  # timeout is how long the check's test may run. A CI job ends after 120 minutes, with the builds.
  e2eWithin =
    timeout: name: run: extraImages:
    chalkos.lib.e2eCheck {
      inherit pkgs run timeout;
      goPackage = chalkos-k8s;
      name = "chalkos-k8s-e2e-${name}";
      images = {
        CHALKOS_K8S_IMAGE_DIR = image;
      }
      // extraImages;
      # The container images the test's registry serves: a map from reference to OCI layout.
      vars.CHALKLAB_K8S_IMAGES = "${kubernetesImages}/images.json";
      # The secrets file of the cluster net, to which TestKubernetesBGP's router belongs.
      vars.CHALKLAB_NET_SECRETS = "${../test/fixtures/secrets/net.json}";
      secrets = ../test/fixtures/secrets/lab.json;
      fixtures = ../test/fixtures/lab;
      # TestKubernetesWithoutKubeProxy runs the commands of the networking page with it.
      tools = [ pkgs.kubectl ];
    };
in
{
  # A control plane and a worker: bring-up from nothing, pods on both nodes, the status, a changed
  # Addon document, the cluster registry, a changed and a refused control-plane flag, renewals, one
  # delivery of a changed Addon document with the materials of a stopped rotation, rotations, a
  # config that takes the worker out of its cluster for a while, and the removal of the worker with
  # the revocation of its name.
  cluster = e2e "cluster" "^TestKubernetesCluster$" { };
  # A control plane and a worker: bring-up, then a reboot of the worker and of the control plane. After
  # each reboot, the gate node-ready also waits for flannel's new pod.
  reboot = e2e "reboot" "^TestKubernetesReboot$" { CHALKOS_K8S_IMAGE_DIR = cniGateImage; };
  # BGP and BFD between a k8s node and a chalkos-router router, without a Kubernetes cluster. The
  # k8s node's boot is healthy without one.
  bgp = e2e "bgp" "^TestKubernetesBGP$" { CHALKOS_K8S_ROUTER_IMAGE_DIR = routerImage; };
  # Three control planes behind a VIP: bring-up, a rotation of the Kubernetes CAs, a reboot of each,
  # starting with the VIP's holder, a reboot that is called off, then the removal of the VIP's
  # holder. nightlyOnly means the label e2e does not run it on a pull request; the label e2e:ha
  # does.
  ha = e2e "ha" "^TestKubernetesHA$" { } // {
    nightlyOnly = true;
  };
  # Three control planes, of which two are lost for good: the refusals of chalkctl k8s etcd-recover,
  # the recovery of etcd on the last one after a reset, and the reinstall and join of the other two.
  # It brings the cluster up nearly twice, so it may take longer, and only the label
  # e2e:etcd-recover runs it on a pull request.
  etcd-recover = e2eWithin "90m" "etcd-recover" "^TestKubernetesEtcdRecover$" { } // {
    nightlyOnly = true;
  };
  # A control plane and a worker: the switch of a running cluster to images without kube-proxy, with
  # the commands of docs/how-it-works/networking.md, and a rollback. It needs four reboots, so only
  # the label e2e:kube-proxy runs it on a pull request.
  kube-proxy =
    e2e "kube-proxy" "^TestKubernetesWithoutKubeProxy$" {
      CHALKOS_K8S_WITHOUT_KUBE_PROXY_IMAGE_DIR = withoutKubeProxyImage;
      CHALKOS_K8S_NEXT_MINOR_IMAGE_DIR = nextMinorImage;
    }
    // {
      nightlyOnly = true;
    };
}
