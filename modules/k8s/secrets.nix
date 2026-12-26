# The comments # --8<-- mark the section the docs include.

# The k8s flavor's managed secrets. chalkctl generates the cluster's four CAs, the service-account
# key and the encryption key once per cluster, and issues a kubelet client certificate for each
# worker.
#
# Control planes receive every material with its key, and the node issuer for renewing node
# certificates. Workers receive only the certificates of the Kubernetes CA and the kubelet serving
# CA, and their kubelet's certificate. node.nix grants them to k8s-prepare.
#
# Nothing on a worker verifies a certificate with the kubelet serving CA, because the API server
# alone trusts it. A worker holds its certificate so that chalkctl status lists when the CA that
# issued the kubelet's serving certificate expires. Do not drop it from the share alone:
# k8s-prepare takes a worker without it for a node without materials and removes the kubelet's
# files. Even once k8s-prepare no longer needs it, a rollback to an older image would do that,
# because the node keeps the materials it holds.
{ chalkosLib, ... }:
let
  inherit (chalkosLib) cel;
  ca = commonName: {
    type = "x509-ca";
    subject.commonName = commonName;
    lifetime = "10y";
    group = "cas";
  };
in
{
  config = {
    chalkos.secrets = {
      materials = {
        # A rotation cross-signs the new Kubernetes CA with the old one. From the switch to the
        # finish the API server serves that certificate after its own, so clients that trust only
        # the old CA keep working until they are refreshed.
        ca = ca "kubernetes" // {
          crossSign = true;
        };
        frontProxyCA = ca "front-proxy-ca";
        etcdCA = ca "etcd-ca";
        kubeletServingCA = ca "kubelet-serving-ca";
        serviceAccountKey = {
          type = "signing-key";
          algorithm = "ecdsa-p256";
        };
        encryptionKey = {
          type = "named-symmetric-key";
          bytes = 32;
          nameTemplate = "chalkos-{time}";
        };
      };
      # --8<-- [start:shares]
      leaves.kubeletClient = {
        from = "ca";
        subject = {
          commonName = cel "'system:node:' + node.name";
          organizations = [ "system:nodes" ];
        };
        usages = [ "client" ];
        lifetime = "1y";
      };
      shares = [
        {
          to = cel "role.coordinator";
          key = [
            "ca"
            "frontProxyCA"
            "etcdCA"
            "kubeletServingCA"
            "serviceAccountKey"
            "encryptionKey"
            "nodeIssuer"
          ];
        }
        {
          to = cel "!role.coordinator";
          trust = [
            "ca"
            "kubeletServingCA"
          ];
          leaves = [ "kubeletClient" ];
        }
      ];
      # --8<-- [end:shares]
    };
  };
}
