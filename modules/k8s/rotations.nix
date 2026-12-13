# The rotations of the flavor's materials, chalkctl rotate lab/<target>, in the phases accept,
# switch, refresh and finish, which deliver every holder its materials. None pauses: each finish
# waits for its guards instead, which --finish-now passes unless a guard keeps data readable.
#   - cas, the group of the cluster's four CAs: the control planes take each phase one at a time,
#     each counting once its components run on the new files; the last one restarts the add-ons
#     in its turn, whose pods read the CAs at start. Once every node applied the refresh, every
#     node's kubelet, workers' included, gets a serving certificate of the new kubelet serving
#     CA. The API server serves the new Kubernetes CA cross-signed by the old one from the switch
#     to the finish, so kubeconfigs and pods that trust the old CA alone keep verifying it. The
#     finish waits for the kubeconfigs k8s kubeconfig wrote (derivesFrom) to be refreshed, and
#     for podsTrustCA: no running pod read its service account's CAs before the rotation began.
#   - serviceAccountKey: the control planes in turn; once every one applied the refresh, the
#     add-ons restart, so their pods get tokens of the new key. The finish comes no earlier than
#     the cluster's longest token lifetime after the switch, and waits for tokensCurrent: no pod
#     may still hold a projected token of the old key, and no Secret holds one.
#   - encryptionKey: the control planes in turn; once every one applied the refresh, the
#     encrypted objects are rewritten with the new key. The finish waits for encryptedCurrent,
#     which --finish-now never passes: etcd holds no object of the old key.
{ chalkosLib, config, ... }:
let
  inherit (chalkosLib) cel on;
  inherit (config.chalkos) hooks;
  anyControlPlane = on.anyOf (cel "role.coordinator");
  inTurn = {
    each = cel "role.coordinator";
    gate = hooks.components-current.on on.target { };
  };
in
{
  chalkos.orchestration.rotations = {
    cas = inTurn // {
      # Only the leading controller-manager publishes kube-root-ca.crt, from the CAs it read when it
      # started, and the lease does not follow the turn. In the last control plane's turn every
      # other one runs on the phase's CAs, so kube-root-ca.crt gets them whichever one leads.
      hooks = [
        (hooks.restart-addons.on on.target {
          when = cel "cel.bind(cps, cluster.nodes.filter(n, n.role.coordinator), cps[size(cps) - 1].name == node.name)";
        })
      ];
      # Once every node applied the refresh, the new kubelet serving CA issues: every kubelet,
      # workers' too, gets a serving certificate of it, which the finish leaves the only one the
      # API server trusts for exec, logs and port forwards.
      refresh = hooks.renew-kubelet-serving.on (on.each (cel "true")) { };
      # Pods that started before the rotation read the old Kubernetes CA alone, and lose the API
      # server at the finish; the add-ons restart in the accept phase, other workloads are the
      # cluster's own.
      finishGuards.podsTrustCA = hooks.pods-trust-ca.on anyControlPlane { } // {
        expectWithin = "30m";
      };
    };
    serviceAccountKey = inTurn // {
      refresh = hooks.restart-addons.on anyControlPlane { };
      # The longest token lifetime the API server issues, the Cluster document's, 3600 seconds
      # unless it names another. It covers tokens held outside pods, which no hook sees.
      finishAfter = cel ''
        cel.bind(c, cluster.nodes.filter(n, n.role.coordinator)[0].config.documents.filter(d, d.kind == "Cluster")[0].spec,
          duration(string(has(c.serviceAccount) && has(c.serviceAccount.maxTokenExpirationSeconds)
            ? c.serviceAccount.maxTokenExpirationSeconds : 3600) + "s"))'';
      # RETRY while kubelets have yet to renew pods' projected tokens of the old key, DENIED while
      # a Secret holds a token of it, which nothing signs again.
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
      # Removing the old key while etcd holds objects of it makes them unreadable: --finish-now
      # does not pass the guard, and a RETRY rewrites them again.
      finishGuards.encryptedCurrent = hooks.encrypted-current.on anyControlPlane { } // {
        refreshOnRetry = true;
        overridable = false;
        timeout = "5m";
      };
    };
  };
}
