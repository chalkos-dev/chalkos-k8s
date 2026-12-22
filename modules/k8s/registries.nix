# Registry settings of the node. containerd's mirrors come from the Mirror and Registry documents
# and, for the cluster registry, from its ClusterRegistry and the node's static addresses. The
# kubelet's registry credentials come from the Registry documents.
{
  chalkos-k8s,
  chalkosLib,
  config,
  lib,
  ...
}:
let
  inherit (chalkosLib) cel;
  oci = "oci.chalkos.dev/v1alpha1";
  k8s = "k8s.chalkos.dev/v1alpha1";
  clusterRegistry = config.chalkos.k8s.registry.enable;
in
{
  config = {
    # Writes a hosts.toml for each registry in the Mirror and Registry documents. containerd can
    # then also reach a registry over plain HTTP if its Registry allows it. The files replace
    # /run/containerd/certs.d in one rename, so containerd never sees a mix of two configs or none
    # at all. If a document cannot be read, the old files stay.
    #
    # The endpoints of the cluster registry come first, starting with the one this node serves
    # itself, which is found by the node's static addresses. containerd verifies them with the
    # cluster CAs in /run/chalkos/node and presents the node's certificate. chalkd grants that to
    # the unit and restarts it on renewal.
    systemd.services.k8s-registry-mirrors = {
      description = "Write containerd's registry hosts from the config";
      chalkos.kinds = [
        "Mirror"
        "Registry"
      ]
      ++ lib.optionals clusterRegistry [
        "ClusterRegistry"
        "Network"
      ];
      wantedBy = [ "containerd.service" ];
      before = [ "containerd.service" ];
      after = [ "chalkos-config.service" ];
      # It only reads documents and writes below /run/containerd, where the rename also happens, so
      # it needs no capability.
      serviceConfig = chalkosLib.sandbox.hardened // {
        ReadWritePaths = [ "/run/containerd" ];
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${lib.getExe chalkos-k8s} registry-mirrors";
      };
    };

    # Writes the config of the kubelet's credential provider, which is chalkos-k8s, and the node's
    # registry credentials. They come from the Registry documents and the passwords chalkd grants
    # the unit. Only root can read the credentials' directory.
    systemd.services.k8s-registry-credentials = {
      description = "Write the kubelet's registry credentials from the config";
      chalkos.kinds = [ "Registry" ];
      wantedBy = [ "multi-user.target" ];
      before = [ "kubelet.service" ];
      after = [ "chalkos-config.service" ];
      # It only reads the documents and its credentials and writes to /run/k8s, so it needs no
      # capability.
      serviceConfig = chalkosLib.sandbox.hardened // {
        ReadWritePaths = [ "/run/k8s" ];
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${lib.getExe chalkos-k8s} registry-credentials";
      };
    };

    chalkos.secrets.grantTo."k8s-registry-mirrors.service" = lib.mkIf clusterRegistry [ "node" ];

    # The unit reads its documents only when it starts. These are Mirror and Registry and, for the
    # cluster registry, ClusterRegistry and the Network documents with the node's static addresses.
    # hosts.toml contains no password, so a changed Secret alone does not restart it.
    chalkos.effects.registry-mirrors = {
      when = lib.concatStringsSep " || " (
        [
          (cel.specsChanged oci "Mirror")
          (cel.specsChanged oci "Registry")
        ]
        ++ lib.optionals clusterRegistry [
          (cel.specsChanged k8s "ClusterRegistry")
          "(size(${
            cel.documents "config" k8s "ClusterRegistry"
          }) > 0 && ${cel.specsChanged "networkd.chalkos.dev/v1alpha1" "Network"})"
        ]
      );
      restart = [ "k8s-registry-mirrors.service" ];
    };
    # The kubelet reads its credential provider's config when it starts and caches the answers.
    # After a change of a Registry or of a password it references, write the files again and restart
    # the kubelet to empty the cache. Its pods keep running.
    chalkos.effects.registry-credentials = {
      kinds = [ "Registry" ];
      restart = [
        "k8s-registry-credentials.service"
        "kubelet.service"
      ];
    };
  };
}
