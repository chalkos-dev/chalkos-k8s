#!/usr/bin/env bash
# Updates the vendorHash in nix/packages/chalkos-k8s.nix after a change of go.mod or go.sum. It
# builds the package with an empty hash and takes the correct one from Nix's error message.
set -euo pipefail
file=nix/packages/chalkos-k8s.nix
sed -i -E 's#vendorHash = "sha256-[^"]*";#vendorHash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=";#' "$file"
log=$(nix build --no-link .#chalkos-k8s 2>&1 || true)
hash=$(sed -nE 's/^[[:space:]]*got:[[:space:]]*(sha256-[A-Za-z0-9+\/=]+)$/\1/p' <<<"$log" | head -n 1)
if [ -z "$hash" ]; then
  git checkout -- "$file"
  echo "the build reported no vendor hash:" >&2
  echo "$log" >&2
  exit 1
fi
sed -i -E "s#vendorHash = \"sha256-[^\"]*\";#vendorHash = \"$hash\";#" "$file"
echo "vendorHash = $hash"
