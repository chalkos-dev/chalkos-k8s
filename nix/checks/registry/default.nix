# The VM check registry. chalkos-k8s-registry serves the cluster registry on 127.0.0.1:5000.
# test/registrycheck/certs writes the node certificate and trust that chalkd would provide. The
# check proves that:
#
# - an admin's client certificate can push the pause image with skopeo, as in the docs,
# - a reader's certificate can pull but not push,
# - a pull without a certificate is refused,
# - the hooks of registry.nix reach the registry from the sandbox that the image gives them. While
#   the registry of a serving node is stopped they answer RETRY, and once it runs again OK. Without
#   the node's registry.env they answer that the node serves no registry,
# - the registry's socket lists the repository, as the diagnostic k8s-registry does,
# - a node certificate of a second cluster, whose CA is a reader CA, can pull but not push.
#
# It uses one VM of 1 GiB.
{
  pkgs,
  lib,
  chalkos-k8s,
  images,
  # The evaluated image whose hooks the check runs.
  nixos,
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
  # Scripts that run the image's registry hooks much like chalkd: each in a transient unit with the
  # settings of the hook's sandbox and an empty /run/chalkos, and with the request on standard
  # input. chalkd's other settings for hooks do not hide anything that these hooks need.
  hookScripts = lib.genAttrs [ "registry-catalog" "registry-delete" "registry-gc" ] (
    name:
    let
      hook = nixos.config.chalkos.hooks.${name};
      propertyValue =
        value:
        if lib.isBool value then
          lib.boolToYesNo value
        else
          lib.concatMapStringsSep " " toString (lib.toList value);
    in
    pkgs.writeShellScript "run-${name}" (
      lib.escapeShellArgs (
        [
          "systemd-run"
          "--pipe"
          "--wait"
          "--quiet"
          "--collect"
          "--property=TemporaryFileSystem=/run/chalkos:ro"
        ]
        ++ lib.mapAttrsToList (setting: value: "--property=${setting}=${propertyValue value}") hook.sandbox
        ++ [ "--" ]
        ++ map toString hook.program
      )
    )
  );
  # The directory of registry.env, which chalkd renders on a node that serves the registry.
  outputDir = nixos.config.chalkos.outputs.k8s-registry.dir;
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
    import json
    import shlex

    hook_scripts: dict[str, str] = ${builtins.toJSON hookScripts}


    def expect_answers(result: str, messages: dict[str, str]) -> None:
        """Run each registry hook and compare its result and the start of its message."""
        for name, message in messages.items():
            # Only registry-delete takes an argument. It names a tag that the registry does not have.
            args = {"image": "registry.k8s.io/pause:none"} if name == "registry-delete" else {}
            request = json.dumps(
                {
                    "apiVersion": "hook.chalkos.dev/v1",
                    "method": "METHOD_RUN",
                    "callId": "check",
                    "run": {"hook": name, "args": args},
                }
            )
            out = machine.succeed(f"echo {shlex.quote(request)} | {hook_scripts[name]}")
            answer = json.loads(out)["run"]
            assert answer["result"] == result and answer["message"].startswith(message), (
                f"{name} answered {out}, want {result} {message}"
            )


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

    machine.succeed(
        "mkdir -p ${outputDir}",
        "echo PORT=5000 > ${outputDir}/registry.env",
    )
    served = {
        "registry-catalog": "images: 1",
        "registry-delete": "holds no ",
        "registry-gc": "freed ",
    }
    expect_answers("RESULT_OK", served)
    # systemd removes the registry's socket on every stop, but registry.env stays.
    machine.succeed("systemctl stop k8s-registry.service")
    expect_answers(
        "RESULT_RETRY", dict.fromkeys(hook_scripts, "the registry does not answer: ")
    )
    machine.succeed("systemctl start k8s-registry.service")
    expect_answers("RESULT_OK", served)
    # Without registry.env the node serves no registry, although its socket is there.
    machine.succeed("rm ${outputDir}/registry.env")
    expect_answers(
        "RESULT_OK", dict.fromkeys(hook_scripts, "serves no cluster registry")
    )
    # Leave no /run/chalkos behind. A step below that puts a link of this name there would get it
    # inside the directory instead. Not earlier, because systemd creates the directory again for
    # each hook's unit.
    machine.succeed("rm -r /run/chalkos")

    out = machine.succeed("${lib.getExe registry} catalog ${socket}")
    assert "registry.k8s.io/pause" in out, out
  '';
}
