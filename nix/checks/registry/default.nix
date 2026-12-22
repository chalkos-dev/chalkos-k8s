# The VM check registry. chalkos-k8s-registry serves the cluster registry on 127.0.0.1:5000.
# test/registrycheck/certs writes the node certificate and trust that chalkd would provide. The
# check proves that:
#
# - an admin's client certificate can push the pause image with skopeo, as in the docs,
# - a reader's certificate can pull but not push,
# - a pull without a certificate is refused,
# - the registry's socket lists the repository, as the diagnostic k8s-registry does,
# - a node certificate of a second cluster, whose CA is a reader CA, can pull but not push.
#
# It uses one VM of 1 GiB.
{
  pkgs,
  lib,
  chalkos-k8s,
  images,
}:
let
  registry = pkgs.callPackage ../../packages/chalkos-k8s-registry.nix { };
  certs = pkgs.runCommand "chalkos-k8s-registry-check-certs" { } ''
    ${
      chalkos-k8s.overrideAttrs {
        pname = "chalkos-k8s-registry-check-certs";
        subPackages = [ "test/registrycheck/certs" ];
        meta.mainProgram = "certs";
      }
    }/bin/certs $out
  '';
  pause = lib.findFirst (ref: lib.hasPrefix "registry.k8s.io/pause:" ref) null (
    lib.attrNames images.layouts
  );
  layout = images.layouts.${pause};
  socket = "/run/k8s-registry/registry.sock";
  target = "docker://127.0.0.1:5000/registry.k8s.io/pause:check";
in
pkgs.testers.runNixOSTest {
  name = "chalkos-k8s-registry";
  nodes.machine = {
    virtualisation.memorySize = 1024;
    environment.systemPackages = [ pkgs.skopeo ];
    users.users.k8s-registry = {
      isSystemUser = true;
      group = "k8s-registry";
    };
    users.groups.k8s-registry = { };
    # The registry as in registry.nix, but with the check's credentials and trust instead of
    # chalkd's.
    systemd.services.k8s-registry = {
      wantedBy = [ "multi-user.target" ];
      serviceConfig = {
        Type = "notify";
        User = "k8s-registry";
        Group = "k8s-registry";
        LoadCredential =
          map (f: "${f}:${certs}/credentials/${f}") [
            "material_node.cert.pem"
            "material_node.key.pem"
          ]
          ++ [ "reader-cas.pem:${certs}/reader-cas.pem" ];
        ExecStart = "${lib.getExe registry} serve --port 5000 --socket ${socket} --storage /var/lib/k8s-registry --trust ${certs}/trust --reader-cas \${CREDENTIALS_DIRECTORY}/reader-cas.pem";
        StateDirectory = "k8s-registry";
        RuntimeDirectory = "k8s-registry";
        RuntimeDirectoryMode = "0750";
      };
    };
  };
  testScript = ''
    machine.wait_for_unit("k8s-registry.service")
    skopeo = "skopeo --insecure-policy"
    machine.succeed(
        f"{skopeo} copy --dest-cert-dir ${certs}/admin oci:${layout} ${target} >&2"
    )
    out = machine.fail(
        f"{skopeo} copy --dest-cert-dir ${certs}/reader oci:${layout} ${target} 2>&1"
    )
    assert "needs a client certificate of the admin role" in out, out
    machine.succeed(f"{skopeo} inspect --cert-dir ${certs}/reader ${target} >&2")
    out = machine.fail(f"{skopeo} inspect --cert-dir ${certs}/anonymous ${target} 2>&1")
    assert "needs a certificate of the cluster CA" in out, out
    machine.succeed(f"{skopeo} inspect --cert-dir ${certs}/other ${target} >&2")
    out = machine.fail(
        f"{skopeo} copy --dest-cert-dir ${certs}/other oci:${layout} docker://127.0.0.1:5000/registry.k8s.io/pause:other 2>&1"
    )
    assert "needs a client certificate of the admin role" in out, out
    out = machine.succeed("${lib.getExe registry} catalog ${socket}")
    assert "registry.k8s.io/pause" in out, out
  '';
}
