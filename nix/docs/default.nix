# The documentation site, built from zensical.toml and docs/ with the theme of the chalkos sites,
# which comes from the pinned chalkos. The build is strict: it fails on a broken link, on a page
# missing from the navigation and on a navigation entry without a page. Only files tracked by git
# are part of the flake's source.
{ pkgs, chalkos }:
chalkos.lib.docs.mkSite {
  inherit pkgs;
  name = "chalkos-k8s-docs";
  src = pkgs.lib.fileset.toSource {
    root = ../../.;
    fileset = pkgs.lib.fileset.unions [
      ../../zensical.toml
      ../../docs
    ];
  };
}
