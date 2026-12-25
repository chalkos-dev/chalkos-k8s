# The comments # --8<-- mark the section the docs include.

# The output k8s-cluster, from which the flavor's units read the cluster. It has two files, below
# /run/chalkos/outputs/k8s-cluster:
#
# - cluster.json, the cluster, from the Node, Cluster and Flannel documents,
# - node.json, the node's Kubernetes settings, from its Node, Host, Network and Volume documents.
#
# The render fails if the documents describe no valid cluster or settings the kubelet would not
# start with. The node then refuses the delivery.
{
  chalkos-k8s,
  chalkosLib,
  config,
  lib,
  ...
}:
let
  facts = config.environment.etc."chalkos/flavor-facts.json".source;
in
{
  # --8<-- [start:output]
  chalkos.outputs.k8s-cluster = {
    inputs = [
      "Node"
      "Cluster"
      "Endpoint"
      "Host"
      "Network"
      "Volume"
    ]
    ++ lib.optional (config.chalkos.k8s.cni.provider == "flannel") "Flannel";
    render = [
      "${chalkos-k8s}/bin/chalkos-k8s"
      "render"
      "cluster"
      "${facts}"
    ];
    check = chalkosLib.check.run [
      "${chalkos-k8s}/bin/chalkos-k8s"
      "check"
      "cluster"
      "$OUT"
    ];
  };
  # --8<-- [end:output]
}
