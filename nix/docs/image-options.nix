# Generates docs/reference/image-options.md from the options chalkos.k8s.* of the newest minor's KVM
# image. The check image-options fails when the page is outdated. Update it with
# nix build .#image-options-doc && cp result docs/reference/image-options.md
{ pkgs, nixos }:
let
  inherit (pkgs) lib;
  options = lib.filter (o: o.visible && !o.internal) (
    lib.optionAttrSetToDocList nixos.options.chalkos.k8s
  );
  # Makes a value fit in a table cell: one line, with column separators escaped.
  cell = s: lib.replaceStrings [ "\n" "|" ] [ " " "\\|" ] s;
  default =
    o:
    if o ? default then
      (if o.default._type or null == "literalMD" then o.default.text else "`${o.default.text}`")
    else
      "required";
  row = o: "| `${o.name}` | ${cell o.type} | ${cell (default o)} | ${cell o.description} |";
in
pkgs.writeText "image-options.md" ''
  ---
  title: "Image options"
  description: "The options chalkos.k8s.* of an image that imports chalkos-k8s.nixosModules.k8s: the Kubernetes release, the CNI and the features"
  ---

  # Image options

  An image that imports `chalkos-k8s.nixosModules.k8s` takes these options in its modules, beside
  chalkos's own, which [chalkos's image options](https://chalkos.dev/reference/image-options/)
  list. A feature's option, such as `chalkos.k8s.bgp.enable`, adds or leaves out the feature's
  programs, units and kinds; an image without a feature refuses its kinds. This page is generated
  from the options' declarations.

  | Option | Type | Default | Description |
  | --- | --- | --- | --- |
  ${lib.concatMapStringsSep "\n" row options}
''
