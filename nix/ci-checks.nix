# Enumerate the flake exports without building the VM images.
packages: {
  vmChecks = builtins.attrNames packages.vmChecks;
  e2e = builtins.attrNames packages.e2e;
  nightlyOnly = builtins.filter (name: packages.e2e.${name}.nightlyOnly or false) (
    builtins.attrNames packages.e2e
  );
}
