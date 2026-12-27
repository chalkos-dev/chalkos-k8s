# The comments # --8<-- mark the section the docs include.

# The flavor's operations, run as chalkctl k8s <operation> or chalkctl kubernetes <operation>.
# chalkctl reads them from the images' descriptor.
#
#   - kubeconfig writes an admin kubeconfig from kubeconfig.tmpl. chalkctl issues a client
#     certificate for --user from the Kubernetes CA in the secrets file. Its group is bound to
#     cluster-admin by the built-in manifests.
#   - etcd-members lists the members of the cluster's etcd, as seen by the first control plane by
#     name that answers.
#   - etcd-leave takes the control plane --node out of etcd before it is removed for good.
#   - etcd-remove-member removes the member --member, by name or ID, through another control plane.
#     Use it when the control plane is gone.
#   - etcd-recover makes the control plane --node etcd's only member after all others, --lost, were
#     lost for good and etcd has no quorum.
#   - etcd-restart-lock shows etcd's restart reservation, which a control plane holds during a
#     renewal, a reboot or a delivery.
#   - etcd-restart-unlock deletes that reservation after its holder was lost, if --holder still
#     holds it, on the lease --lease when given.
{
  chalkosLib,
  config,
  lib,
  ...
}:
let
  inherit (chalkosLib) cel on;
  inherit (config.chalkos) hooks;
  str =
    description:
    lib.mkOption {
      type = lib.types.str;
      default = "";
      inherit description;
    };
  bool =
    description:
    lib.mkOption {
      type = lib.types.bool;
      default = false;
      inherit description;
    };
  leader = str "The member to hand etcd's leadership to when the one removed leads; empty lets etcd choose.";
in
{
  chalkos.orchestration = {
    commands.names = [
      "k8s"
      "kubernetes"
    ];
    operations = {
      kubeconfig = chalkosLib.operation {
        help = "Write an admin kubeconfig of the cluster";
        # The kubeconfig contains a client certificate issued from ca and trusts ca's certificates,
        # so a rotation of the cas group makes it stale.
        derivesFrom = [ "ca" ];
        args = {
          user = lib.mkOption {
            type = lib.types.str;
            default = "admin";
            description = "The user the client certificate names.";
          };
          validity = lib.mkOption {
            type = chalkosLib.types.duration;
            default = "8h";
            description = "How long the client certificate is valid.";
          };
        };
        steps = [
          (on.engine.issue {
            name = "credential";
            from = "ca";
            subject = {
              commonName = cel "args.user";
              # Same as ClusterAdminGroup in pkg/kubernetes/pki. Unlike system:masters, RBAC can
              # unbind it.
              organizations = [ "chalkos:cluster-admins" ];
            };
            validity = cel "args.validity";
          })
          (on.engine.render {
            template = ./kubeconfig.tmpl;
            values = {
              cluster = cel "cluster.name";
              user = cel "args.user";
              endpoint = cel.endpointURL "config.documents.Cluster.spec.endpoint";
              # Trust every CA certificate the nodes accept, so that the file keeps working during a
              # rotation of the CA.
              trust = cel "materials.ca.trust";
              credential = cel "steps.credential";
            };
            output = {
              name = "kubeconfig";
              type = "credential";
              file = {
                default = "kubeconfig";
                mode = "0600";
              };
            };
          })
        ];
      };
      # --8<-- [start:etcd-members]
      etcd-members = chalkosLib.operation {
        help = "List the members of the cluster's etcd";
        steps = [
          (hooks.etcd-members.on (on.anyOf (cel "role.coordinator")) {
            output = {
              name = "members";
              type = "table";
            };
          })
        ];
      };
      # --8<-- [end:etcd-members]
      etcd-leave = chalkosLib.operation {
        help = "Take a control plane out of the cluster's etcd";
        args = {
          node = str "The control plane that leaves.";
          throughOthers = bool "Remove its member through the other members although it does not answer itself, as when the node lost its pinned address.";
          inherit leader;
        };
        steps = [
          (hooks.etcd-leave.on (on.anyOf (cel "role.coordinator && node.name == args.node")) {
            args = {
              throughOthers = cel "args.throughOthers";
              leader = cel "args.leader";
            };
            output = {
              name = "left";
              type = "text";
            };
          })
        ];
      };
      etcd-remove-member = chalkosLib.operation {
        help = "Remove a member from the cluster's etcd through another control plane";
        args = {
          member = str "The member to remove, by name or ID.";
          ignoreQuorum = bool "Remove it although the voters left would not keep a healthy quorum.";
          inherit leader;
        };
        steps = [
          (hooks.etcd-remove-member.on (on.anyOf (cel "role.coordinator && node.name != args.member")) {
            args = {
              member = cel "args.member";
              ignoreQuorum = cel "args.ignoreQuorum";
              leader = cel "args.leader";
            };
            output = {
              name = "removed";
              type = "text";
            };
          })
        ];
      };
      etcd-recover = chalkosLib.operation {
        help = "Recover etcd on the last control plane after all others were lost for good";
        args = {
          node = str "The control plane that keeps its etcd data and becomes etcd's only member.";
          lost = lib.mkOption {
            type = lib.types.listOf lib.types.str;
            default = [ ];
            description = "All other members of etcd, by name or ID. Their machines have to be powered off for good.";
          };
        };
        steps = [
          (hooks.etcd-recover.on (on.anyOf (cel "role.coordinator && node.name == args.node")) {
            args.lost = cel "args.lost";
            output = {
              name = "recovered";
              type = "text";
            };
          })
        ];
      };
      etcd-restart-lock = chalkosLib.operation {
        help = "Show which control plane holds etcd's restart reservation";
        steps = [
          (hooks.etcd-restart-lock.on (on.anyOf (cel "role.coordinator")) {
            output = {
              name = "lock";
              type = "text";
            };
          })
        ];
      };
      etcd-restart-unlock = chalkosLib.operation {
        help = "Delete etcd's restart reservation of a holder, as after the holder was lost";
        args = {
          holder = str "The holder whose reservation to delete, as etcd-restart-lock shows it.";
          lease = str "The ID of the reservation's lease, as etcd-restart-lock shows it; any lease when empty.";
        };
        steps = [
          (hooks.etcd-restart-unlock.on (on.anyOf (cel "role.coordinator")) {
            args = {
              holder = cel "args.holder";
              lease = cel "args.lease";
            };
            output = {
              name = "unlocked";
              type = "text";
            };
          })
        ];
      };
    };
  };
}
