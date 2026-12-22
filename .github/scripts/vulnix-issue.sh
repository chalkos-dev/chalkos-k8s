#!/usr/bin/env bash
# Turns the nightly vulnix reports into the body of the security issue, printed to standard output.
# The body has one row per image, package and CVE with a CVSS v3 score of 7 or more. Whitelisted
# matches are left out, because vulnix does not list them in affected_by.
#
#   vulnix-issue.sh REPORTS PREVIOUS NEW
#
# REPORTS is a directory with one vulnix JSON report per image, named after the image. PREVIOUS is
# the body of the last such issue. Rows missing from PREVIOUS are written to the file NEW. If NEW
# stays empty, the issue does not need an update.
set -euo pipefail

reports=$1 previous=$2 new=$3

rows=$(for report in "$reports"/*.json; do
  jq -r --arg image "$(basename "$report" .json)" '.[] | (.pname // .name) as $package
    | .cvssv3_basescore as $scores
    | .affected_by[] | select(($scores[.] // 0) >= 7)
    | "| \($image) | \($package) | \(.) | \($scores[.]) |"' "$report"
done | sort -u)

: >"$new"
while IFS= read -r row; do
  [ -n "$row" ] || continue
  # Compare the image, package and CVE only, so that a changed score does not count as new.
  key=${row% | *}
  if ! grep -qF -- "$key |" "$previous"; then
    echo "$row" >>"$new"
  fi
done <<<"$rows"

cat <<EOF
vulnix matches these CVEs with a CVSS v3 score of 7 or more to the packages of the release images,
and neither chalkos's whitelist nor \`.github/vulnix-whitelist.toml\` holds them. Update chalkos,
whose nixpkgs the images build with, to fix a real match. Add one that does not apply, with its
reason, to chalkos's whitelist when the package comes from chalkos, and to this repository's
otherwise. The nightly run adds a comment for each new match; closing the issue acknowledges the
matches it lists.

| Image | Package | CVE | CVSS v3 |
| --- | --- | --- | ---: |
$rows
EOF
