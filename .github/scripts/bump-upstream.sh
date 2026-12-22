#!/usr/bin/env bash
# Moves the dependency DEP to REF. DEP is a repository of chalkos-dev, such as chalkos. REF is a
# release tag, or a commit if the change has no release yet.
#
#   bump-upstream.sh DEP REF
#
# The flake input is updated first, because the development shell takes its Go version from there.
# go.mod follows. If the new release of DEP requires newer versions of other chalkos-dev
# repositories, their flake inputs move to those versions as well. Last come the vendor hash and, if
# the flake has a generate app, the generated files.
set -euo pipefail

dep=$1 ref=$2
system=x86_64-linux

# pin INPUT REF points the flake input INPUT to REF and locks it.
pin() {
  sed -i -E "s#(inputs\\.$1\\.url = \"github:chalkos-dev/$1/)[^\"]*\"#\\1$2\"#" flake.nix
  grep -q "inputs\\.$1\\.url = \"github:chalkos-dev/$1/$2\"" flake.nix || {
    echo "error: flake.nix has no input $1 of github:chalkos-dev/$1" >&2
    exit 1
  }
  nix flake update "$1"
}

pin "$dep" "$ref"
nix develop --command go get "github.com/chalkos-dev/$dep@$ref"
nix develop --command go mod tidy

sed -nE 's#^ *inputs\.([a-z0-9-]+)\.url = "github:chalkos-dev/\1/([^"]*)";.*#\1 \2#p' flake.nix |
  while read -r input pinned; do
    [ "$input" != "$dep" ] || continue
    required=$(nix develop --command go list -m -f '{{.Version}}' "github.com/chalkos-dev/$input" 2>/dev/null) || continue
    if [ "$required" != "$pinned" ]; then
      echo "$input: $pinned -> $required, as go.mod requires"
      pin "$input" "$required"
    fi
  done

.github/scripts/vendor-hash.sh
if nix eval --raw ".#apps.$system.generate.type" >/dev/null 2>&1; then
  nix run .#generate
fi
