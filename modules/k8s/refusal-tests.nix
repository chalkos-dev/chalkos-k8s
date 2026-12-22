# Makes image tests of refusals from a JSON file. The file has:
#
# - base: the documents of every case's config,
# - cases: by name, the documents the case adds and the refusals its config must get, in the format
#   of chalkos.tests. An added document replaces the one of the same kind and name in base.
#
# A case with before tests a change. The old config is base with the documents of before; an empty
# list means only base. facts sets the facts the rules read, such as the materials the node holds.
# They are the same before and after the change.
#
# The tests are named <prefix>-<case>. Each case needs its own config, because the schemas stop at
# the first document they refuse, and the rules skip a config with bad references or duplicates.
{ lib, pkgs }:
prefix: file:
let
  inherit (lib.importJSON file) base cases;
  key = d: "${d.kind}/${d.metadata.name}";
  config =
    name: documents:
    let
      kept = lib.filter (b: !lib.any (d: key d == key b) documents) base;
    in
    # JSON is valid YAML. Write one document per line.
    pkgs.writeText "${prefix}-${name}.yaml" (
      lib.concatMapStringsSep "---\n" (d: builtins.toJSON d + "\n") (kept ++ documents)
    );
in
lib.mapAttrs' (
  name: c:
  lib.nameValuePair "${prefix}-${name}" (
    {
      node = "r1";
      config = config name c.documents;
      inherit (c) refusals;
    }
    // lib.optionalAttrs (c ? before) { before = config "${name}-before" c.before; }
    // lib.optionalAttrs (c ? facts) {
      inherit (c) facts;
      oldFacts = c.facts;
    }
  )
) cases
