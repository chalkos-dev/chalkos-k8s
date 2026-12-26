# Checks of the settings of the flavor's units:
#
# - unit-sandbox: no unit has the full capability bounding set, unless mayRunAsFullRoot says why.
#   chalkos has a check of the same name (nix/checks/hardening.nix there), which covers only
#   chalkos's own modules.
# - unit-settings: the units keep settings whose loss only tests on nodes would show, and
#   k8s-prepare, k8s-agent and k8s-vip stay health units.
#
# Neither shows that a unit works in its sandbox. Only the end-to-end tests do.
{
  pkgs,
  # The flake's source, which has the flavor's modules.
  outPath,
  # The evaluated images by name. Together they have every unit of the flavor.
  nixos,
}:
let
  inherit (pkgs) lib;
  # The units of the flavor's modules that keep every capability, each with the reason.
  mayRunAsFullRoot = {
    containerd = "runs the containers, which may be privileged; containerd.nix drops the capabilities no container may hold";
    kubelet = "mounts the pods' volumes, which the host and the containers must see, and manages their cgroups and devices";
    k8s-nvidia-cdi = "runs NVIDIA's tools, which create the GPUs' device files; the capabilities this takes are not yet tested on a node with a GPU";
  };
  # Whether the unit keeps every capability: it has no CapabilityBoundingSet, or one that only lists
  # dropped capabilities, ~CAP_.... An empty list writes no CapabilityBoundingSet= at all, and
  # systemd also recognises a ~ after leading whitespace.
  fullRoot =
    service:
    let
      capabilities = service.serviceConfig.CapabilityBoundingSet or null;
    in
    capabilities == null
    || capabilities == [ ]
    || lib.any (capability: lib.hasPrefix "~" (lib.trim capability)) (lib.toList capabilities);
  # The enabled units of the image that the flavor's modules define or change.
  flavorUnits =
    image:
    lib.filter (unit: image.config.systemd.services.${unit}.enable) (
      lib.unique (
        lib.concatMap (
          definition:
          lib.optionals (lib.hasPrefix "${outPath}/modules/" definition.file) (lib.attrNames definition.value)
        ) image.options.systemd.services.definitionsWithLocations
      )
    );
  fullRootUnits =
    image: lib.filter (unit: fullRoot image.config.systemd.services.${unit}) (flavorUnits image);
  # The entries of mayRunAsFullRoot that no image needs. If the units are no longer found by their
  # modules' paths, these are all entries, and the check fails.
  staleEntries = lib.subtractLists (lib.concatMap fullRootUnits (lib.attrValues nixos)) (
    lib.attrNames mayRunAsFullRoot
  );

  # The units that use rootSandbox of modules/k8s/default.nix.
  rootSandboxed = [
    "k8s-prepare"
    "k8s-controlplane"
    "k8s-agent"
    "k8s-vip"
  ];
  writesToRun =
    image: unit:
    !lib.elem "/run" (image.config.systemd.services.${unit}.serviceConfig.ReadOnlyPaths or [ ]);
  # The units that chalkos.upgrade.healthUnits must name. No end-to-end test shows that one is
  # missing there, because all of these units start in the tests' images.
  requiredHealthUnits = [
    "k8s-prepare.service"
    "k8s-agent.service"
    "k8s-vip.service"
  ];
  # The flavor's units among the health units of the image.
  healthUnits =
    image:
    lib.intersectLists (map (lib.removeSuffix ".service") image.config.chalkos.upgrade.healthUnits) (
      flavorUnits image
    );
  conditions =
    image: unit:
    lib.filter (lib.hasPrefix "Condition") (
      lib.attrNames image.config.systemd.services.${unit}.unitConfig
    );

  # Builds the check called name. failuresOf returns what is wrong in an image, and otherFailures
  # are not about a single image.
  check =
    name: failuresOf: otherFailures:
    let
      failures =
        lib.concatLists (
          lib.mapAttrsToList (
            imageName: image: map (failure: "${imageName}'s ${failure}") (failuresOf image)
          ) nixos
        )
        ++ otherFailures;
    in
    pkgs.runCommand "chalkos-k8s-${name}" { } ''
      fail() { echo "error: $*" >&2; failed=1; }
      ${lib.concatMapStrings (failure: "fail ${lib.escapeShellArg failure}\n") failures}
      [ -z "''${failed:-}" ] || exit 1
      touch $out
    '';
in
{
  unit-sandbox =
    check "unit-sandbox"
      (
        image:
        map (
          unit:
          "${unit} keeps every capability: give it a CapabilityBoundingSet, as chalkosLib.sandbox.hardened does, or list it in mayRunAsFullRoot in nix/checks/hardening.nix with the reason"
        ) (lib.subtractLists (lib.attrNames mayRunAsFullRoot) (fullRootUnits image))
      )
      (
        map (
          unit:
          "mayRunAsFullRoot in nix/checks/hardening.nix lists ${unit}, which no image's modules define with every capability"
        ) staleEntries
      );

  unit-settings = check "unit-settings" (
    image:
    lib.optional (
      (image.config.systemd.services.k8s-agent.serviceConfig.RefreshOnReload or null) != "credentials"
    ) "k8s-agent has no RefreshOnReload=credentials: a reload would apply the previous Addon documents"
    ++ map (
      unit:
      "chalkos.upgrade.healthUnits lacks ${unit}: the boot's health check would not require the unit to be active"
    ) (lib.subtractLists image.config.chalkos.upgrade.healthUnits requiredHealthUnits)
    ++ map (
      unit:
      "${unit} is a health unit with ${lib.concatStringsSep ", " (conditions image unit)}: on a node that does not meet the condition the unit stays inactive, and no boot is healthy"
    ) (lib.filter (unit: conditions image unit != [ ]) (healthUnits image))
    ++ map (
      unit:
      "${unit} has no ReadOnlyPaths=/run: the settings of chalkosLib.sandbox.hardened alone leave /run writable"
    ) (lib.filter (writesToRun image) rootSandboxed)
  ) [ ];
}
