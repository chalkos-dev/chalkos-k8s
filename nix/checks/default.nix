# The repository's checks, in addition to the image's tests: the Go tests and vet, the copied
# schemas, the format of the Go and Nix code, the CI matrix, and that go.mod and flake.lock pin the
# same chalkos and chalkos-router.
{
  pkgs,
  chalkos-k8s,
  outPath,
  vmPackages,
  # The schemas of the newest release's KVM image.
  schemas,
  # Its orchestration descriptor, as JSON.
  orchestration,
}:
{
  # Tests which checks CI selects by label, against the flake's real exports and without booting
  # VMs.
  ci-matrix =
    let
      exports = import ../ci-checks.nix vmPackages;
      vm = map (name: "vmChecks.${name}") (builtins.attrNames vmPackages.vmChecks);
      e2e = map (name: "e2e.${name}") (builtins.attrNames vmPackages.e2e);
    in
    pkgs.runCommand "chalkos-k8s-ci-matrix"
      {
        nativeBuildInputs = [
          pkgs.actionlint
          pkgs.shellcheck
          pkgs.jq
          pkgs.yq-go
        ];
        exports = builtins.toJSON exports;
        expected = builtins.toJSON (e2e ++ vm);
        expectedVM = builtins.toJSON vm;
      }
      ''
        cd ${outPath}
        actionlint -shellcheck shellcheck .github/workflows/{ci,nightly,release}.yml
        selectChecks() {
          jq -ce --arg event "$1" --argjson labels "$2" -f .github/scripts/k8s-checks.jq <<<"$exports"
        }
        test "$(selectChecks schedule null)" = "$expected"
        test "$(selectChecks workflow_dispatch null)" = "$expected"
        test "$(selectChecks pull_request '["vm"]')" = "$expectedVM"
        test "$(selectChecks pull_request '[]')" = '[]'
        test "$(selectChecks pull_request '["e2e:container","vm:unknown"]')" = '[]'
        test "$(selectChecks pull_request '["e2e","vm","e2e:etcd-recover","e2e:ha","e2e:kube-proxy","vm:bgp"]')" = "$expected"
        test "$(selectChecks pull_request '["e2e"]')" = '["e2e.bgp","e2e.cluster","e2e.reboot"]'
        test "$(selectChecks pull_request '["vm:bgp","e2e:bgp"]')" = '["e2e.bgp","vmChecks.bgp"]'
        # The nightly run must fail visibly if one of the exports disappears.
        for group in vmChecks e2e; do
          if exports=$(jq --arg group "$group" '.[$group] = []' <<<"$exports") selectChecks schedule null; then
            echo "accepted an empty $group" >&2
            exit 1
          fi
        done
        labels=$(yq -o=json '[.[].name]' .github/labels.yml)
        for check in $(jq -r '.[]' <<<"$expected"); do
          label="''${check/vmChecks./vm:}"
          label="''${label/e2e./e2e:}"
          jq -e --arg label "$label" 'index($label) != null' <<<"$labels" >/dev/null
          test "$(selectChecks pull_request "[\"$label\"]")" = "[\"$check\"]"
        done
        touch "$out"
      '';

  go-test = chalkos-k8s.overrideAttrs (old: {
    pname = "chalkos-k8s-go-test";
    # Some tests use ip and nft in a network namespace (pkg/netnstest).
    nativeBuildInputs = old.nativeBuildInputs ++ [
      pkgs.iproute2
      pkgs.nftables
    ];
    # TestRemovePhase and TestRevokePhase run phases of this descriptor.
    env = old.env // {
      CHALKOS_K8S_ORCHESTRATION = "${pkgs.writeText "orchestration.json" orchestration}";
    };
    # Without the descriptor these two are skipped, and go test ./... still prints ok. So the check
    # runs them once more and looks for their results.
    buildPhase = ''
      runHook preBuild
      go vet ./...
      go test ./...
      go test -run '^Test(Remove|Revoke)Phase$' -v ./pkg/hooks | tee phases.log
      for name in TestRemovePhase TestRevokePhase; do
        grep -q -e "^--- PASS: $name " phases.log || {
          echo "error: $name did not run" >&2
          exit 1
        }
      done
      runHook postBuild
    '';
    installPhase = "touch $out";
    doCheck = false;
  });

  # The Go tests read a copy of the image's schemas from test/fixtures/schemas. This check fails
  # when the copy is outdated. Build the new one with
  # nix build .#nixosConfigurations.k8s-<minor>-kvm.config.system.build.chalkosSchemas.
  schemas-fixture =
    pkgs.runCommand "chalkos-k8s-schemas-fixture" { nativeBuildInputs = [ pkgs.diffutils ]; }
      ''
        diff -ru ${schemas} ${outPath}/test/fixtures/schemas || {
          echo "error: test/fixtures/schemas differs from the image's schemas; copy them again" >&2
          exit 1
        }
        touch $out
      '';

  lint =
    pkgs.runCommand "chalkos-k8s-lint"
      {
        nativeBuildInputs = [
          pkgs.chalkos.go
          pkgs.nixfmt
          pkgs.deadnix
          pkgs.jq
        ];
      }
      ''
        cd ${outPath}
        go=$(find . -name '*.go')
        if [ -n "$go" ]; then
          unformatted=$(gofmt -l $go)
          if [ -n "$unformatted" ]; then
            echo "error: gofmt would change these files:" >&2
            echo "$unformatted" >&2
            exit 1
          fi
        fi
        # go.mod must require the versions that flake.lock pins: the same commit for a
        # pseudo-version, otherwise the tag in the flake's input.
        for input in chalkos chalkos-router; do
          want=$(grep -oP "github.com/chalkos-dev/$input \Kv\S+" go.mod || true)
          [ -n "$want" ] || continue
          rev=$(jq -r --arg i "$input" '.nodes[$i].locked.rev' flake.lock)
          ref=$(jq -r --arg i "$input" '.nodes[$i].original.ref // .nodes[$i].original.rev' flake.lock)
          case $want in
            *-*-*) [ "''${rev:0:12}" = "''${want##*-}" ] ;;
            *) [ "$ref" = "$want" ] ;;
          esac || {
            echo "error: go.mod requires $input $want, but flake.lock pins $rev ($ref); move both together" >&2
            exit 1
          }
        done
        nix=$(find . -name '*.nix')
        nixfmt --check $nix
        deadnix --fail $nix
        touch $out
      '';
}
