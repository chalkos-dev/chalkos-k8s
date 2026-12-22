# Sets the source hash of each release in modules/k8s/releases.nix, after a change of a version.
# kubelet.nix builds the kubelets from these sources. It needs network access to GitHub. Running it
# again changes nothing.

releases=modules/k8s/releases.nix
if [[ ! -f $releases ]]; then
  echo "error: update-pins runs in the root of the chalkos-k8s repository" >&2
  exit 1
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Fetch each source the way fetchFromGitHub does. A source that is in the store with the right hash
# is not downloaded again.
nix eval --json --file "$releases" >"$work/releases.json"
for minor in $(jq -r 'keys[]' "$work/releases.json"); do
  version=$(jq -r --arg minor "$minor" '.[$minor].version' "$work/releases.json")
  hash=$(jq -r --arg minor "$minor" '.[$minor].hash' "$work/releases.json")
  url=https://github.com/kubernetes/kubernetes/archive/refs/tags/v$version.tar.gz
  if ! nix store prefetch-file --json --unpack --expected-hash "$hash" "$url" >"$work/source.json" 2>/dev/null; then
    nix store prefetch-file --json --unpack "$url" >"$work/source.json"
  fi
  fetched=$(jq -r .hash "$work/source.json")
  if [[ $fetched != "$hash" ]]; then
    # The hash is base64, so / is its only character with a meaning to sed. Using | as the delimiter
    # avoids that.
    sed -i "s|$hash|$fetched|" "$releases"
    echo "Kubernetes $version: source $fetched"
  fi
done
