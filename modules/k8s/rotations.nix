# The comments # --8<-- mark the section the docs include.

# The rotations of the flavor's materials, run with chalkctl rotate lab/<target>. Each has the
# phases accept, switch, refresh and finish, which deliver the materials to every node that holds
# them. In each phase the control planes go one at a time, and each counts once its components run
# on the new files. No rotation pauses; the finish waits for its guards instead. --finish-now skips
# a guard, except the one that keeps data readable.
#
#   - cas rotates the cluster's four CAs. The last control plane restarts the add-ons in its turn,
#     because their pods read the CAs only at the start. After the refresh, every kubelet, including
#     the workers', gets a serving certificate from the new kubelet serving CA. From the switch to
#     the finish the API server also serves the new Kubernetes CA cross-signed by the old one, so
#     kubeconfigs and pods that trust only the old CA keep working. The finish waits until the
#     kubeconfigs written by k8s kubeconfig (derivesFrom) are refreshed. It also waits for
#     podsTrustCA: no running pod may have read its service account's CAs before they had the new CA.
#   - serviceAccountKey restarts the add-ons after the refresh, so that their pods get tokens signed
#     with the new key. The finish waits for the cluster's longest token lifetime after the switch,
#     and for tokensCurrent: no pod may hold a projected token of the old key, and no Secret may
#     contain one.
#   - encryptionKey rewrites the encrypted objects with the new key after the refresh. The finish
#     waits for encryptedCurrent: etcd may hold no object of the old key. --finish-now cannot skip
#     this guard.
{ chalkosLib, config, ... }:
let
  inherit (chalkosLib) cel on;
  inherit (config.chalkos) hooks;
  anyControlPlane = on.anyOf (cel "role.coordinator");
  # Whether the node is the last control plane, which takes its turn after all others.
  lastControlPlane = cel "cel.bind(cps, cluster.nodes.filter(n, n.role.coordinator), cps[size(cps) - 1].name == node.name)";
  # A rotation changes no image, so the gate also checks that the static pods run on the new files.
  # Otherwise the next control plane could restart its etcd member while this one's still restarts.
  inTurn = {
    each = cel "role.coordinator";
    gate = hooks.components-current.on on.target { args.files = cel "true"; };
  };
in
{
  chalkos.orchestration.rotations = {
    # --8<-- [start:cas]
    cas = inTurn // {
      # Restart the add-ons only in the last control plane's turn. Pods get the CAs from
      # kube-root-ca.crt, which only the leading controller-manager publishes, using the CAs it read
      # when it started. The leader may be on any control plane. In the last turn all other
      # controller-managers already run on the phase's CAs, so any leader publishes the right ones.
      hooks = [
        (hooks.restart-addons.on on.target {
          when = lastControlPlane;
        })
      ];
      # If the restart failed, the node already has its materials when the rotation resumes. The gate
      # then finds the add-ons that did not restart, or their pods from before the restart, and the
      # node's turn runs again.
      gate = hooks.components-current.on on.target {
        args = {
          files = cel "true";
          addons = lastControlPlane;
        };
      };
      # Every kubelet, including the workers', gets a serving certificate from the new CA. After the
      # finish the API server trusts only that CA for exec, logs and port forwards.
      refresh = hooks.renew-kubelet-serving.on (on.each (cel "true")) { };
      # Pods that started before every node accepted the new Kubernetes CA may trust only the old one
      # and would lose the API server at the finish. The add-ons restart in the switch phase. Other
      # workloads have to be restarted by the cluster's users.
      finishGuards.podsTrustCA =
        hooks.pods-trust-ca.on anyControlPlane {
          args.accepted = cel "string(rotation.accepted)";
        }
        // {
          expectWithin = "30m";
        };
    };
    # --8<-- [end:cas]
    serviceAccountKey = inTurn // {
      refresh = hooks.restart-addons.on anyControlPlane { };
      # The longest token lifetime the API server issues, from the Cluster document or 3600 seconds
      # by default. This covers tokens used outside pods, which no hook can see.
      finishAfter = cel ''
        cel.bind(c, cluster.nodes.filter(n, n.role.coordinator)[0].config.documents.filter(d, d.kind == "Cluster")[0].spec,
          duration(string(has(c.serviceAccount) && has(c.serviceAccount.maxTokenExpirationSeconds)
            ? c.serviceAccount.maxTokenExpirationSeconds : 3600) + "s"))'';
      # The guard answers RETRY while pods still have projected tokens of the old key, which their
      # kubelets will renew. It answers DENIED while a Secret contains such a token, because nothing
      # signs that one again.
      finishGuards.tokensCurrent =
        hooks.tokens-current.on anyControlPlane {
          args.switched = cel "string(rotation.switched)";
        }
        // {
          expectWithin = "2h";
        };
    };
    encryptionKey = inTurn // {
      refresh = hooks.reencrypt-secrets.on anyControlPlane { };
      # Without the old key, etcd's remaining objects of that key would be unreadable. So
      # --finish-now cannot skip this guard, and a RETRY rewrites the objects again.
      finishGuards.encryptedCurrent = hooks.encrypted-current.on anyControlPlane { } // {
        refreshOnRetry = true;
        overridable = false;
        timeout = "5m";
      };
    };
  };
}
