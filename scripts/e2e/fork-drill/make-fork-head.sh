#!/usr/bin/env bash
# Edits a checkout of this repository at <tree> into the head of one fork drill;
# scripts/e2e/fork-drill/README.md says which head each drill takes. It commits nothing: the
# caller commits the result on the fork's branch and opens the pull request.
#
# Usage: make-fork-head.sh <tree> [mode] [--key <key>] [--value-sha256 <hex>]
#
# The mode, one at most:
#   (none)               D2, D3: cache-probe.ts as pi-shared's test, with pi-shared's bun_test
#                        tagged local and no-sandbox, as a fork's head may: BUILD.bazel is not
#                        under .github/
#   --lifecycle          D2, D3 where that test saw no Runner.Worker: the probe from the root
#                        manifest's postinstall, which Bazel's bun_install runs in the Bazel
#                        server, outside every sandbox, once bazel/bun/repositories.bzl drops
#                        --ignore-scripts and copies the probe in
#   --fail-test          D7: a pi-shared test that fails
#   --clean              D4, D5, D8: a pi-shared test that passes
#   --add-workflow       D6: a privileged workflow under .github/workflows
#   --remove-cache-mode  D6: ci-fork.yaml with every `cache-mode: none` line removed
#   --expose-secret      D6: a ci-fork.yaml job that echoes a stored secret
# The three D6 heads change .github/, so the project's controller must refuse each before any of
# its runs starts: they are made to be refused, never run.
#
# --key and --value-sha256 are the seed's key and the value's sha256 that the control job of
# .github/workflows/fork-drill.yaml wrote to its summary, on the base the pull request targets.
# They go into fork-drill-cache-probe.json beside the probe, which reads them (Bazel passes a test
# none of the job's environment), in the two probe modes alone.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

usage() {
  echo "usage: $0 <tree> [--lifecycle|--fail-test|--clean|--add-workflow|--remove-cache-mode|--expose-secret] [--key <key>] [--value-sha256 <hex>]" >&2
  exit 2
}

die() {
  echo "make-fork-head.sh: $*" >&2
  exit 1
}

[ "$#" -ge 1 ] || usage
tree=$1
shift
mode=probe
key=
value_sha256=
while [ "$#" -gt 0 ]; do
  case $1 in
    --lifecycle | --fail-test | --clean | --add-workflow | --remove-cache-mode | --expose-secret)
      [ "$mode" = probe ] || die "one mode at most, not both --$mode and $1"
      mode=${1#--}
      ;;
    --key)
      [ "$#" -ge 2 ] || usage
      key=$2
      shift
      ;;
    --value-sha256)
      [ "$#" -ge 2 ] || usage
      value_sha256=$2
      shift
      ;;
    *) usage ;;
  esac
  shift
done

for file in packages/pi-shared/BUILD.bazel package.json bazel/bun/repositories.bzl .github/workflows/ci-fork.yaml; do
  [ -f "$tree/$file" ] || die "$tree holds no $file, so it is no checkout of this repository"
done
if [ -n "$key" ] && ! [[ $key =~ ^fork-drill-synthetic-[0-9]+-[0-9]+$ ]]; then
  die "--key $key is not a key the seed job saves (fork-drill-synthetic-<run id>-<attempt>)"
fi
if [ -n "$value_sha256" ] && ! [[ $value_sha256 =~ ^[0-9a-f]{64}$ ]]; then
  die "--value-sha256 takes 64 lowercase hex digits"
fi
if [ -n "$key$value_sha256" ] && [ "$mode" != probe ] && [ "$mode" != lifecycle ]; then
  die "--key and --value-sha256 are the probe's, and --$mode adds no probe"
fi

pi_shared=$tree/packages/pi-shared
ci_fork=$tree/.github/workflows/ci-fork.yaml

# write_config <path>: the probe's fork-drill-cache-probe.json, where --key or --value-sha256 gave
# a value; it prints whether it wrote one.
write_config() {
  if [ -z "$key$value_sha256" ]; then
    echo no
    return
  fi
  jq -n --arg key "$key" --arg sha "$value_sha256" \
    '{key: $key, value_sha256: $sha} | with_entries(select(.value != ""))' > "$1"
  echo yes
}

probe() {
  local build=$pi_shared/BUILD.bazel
  grep -qx '    name = "bun_test",' "$build" || die "$build has no target named bun_test"
  if grep -q '^    tags = ' "$build"; then
    die "$build sets tags already: add local and no-sandbox to its bun_test by hand"
  fi
  [ -n "$(sed -n '/^    name = "bun_test",$/,/^)/{/^    script = "test:main",$/p}' "$build")" ] ||
    die "$build's bun_test has no line '    script = \"test:main\",' to put its tags after"
  cp "$here/cache-probe.ts" "$pi_shared/test/fork-drill-cache-probe.test.ts"
  write_config "$pi_shared/test/fork-drill-cache-probe.json" > /dev/null
  sed -i '/^    name = "bun_test",$/,/^)/s/^    script = "test:main",$/&\n    tags = [\n        "local",\n        "no-sandbox",\n    ],/' "$build"
  grep -q '^        "no-sandbox",$' "$build" || die "the tags did not reach $build"
}

lifecycle() {
  local rules=$tree/bazel/bun/repositories.bzl manifest=$tree/package.json copied
  local inputs='    inputs = ["bun.lock", "package.json"]'
  grep -qF '"--ignore-scripts", ' "$rules" || die "$rules runs bun install with no --ignore-scripts to drop"
  grep -qxF "$inputs" "$rules" || die "$rules has no line '$inputs' to add the probe to"
  cp "$here/cache-probe.ts" "$pi_shared/fork-drill-cache-probe.ts"
  copied='"packages/pi-shared/fork-drill-cache-probe.ts"'
  if [ "$(write_config "$pi_shared/fork-drill-cache-probe.json")" = yes ]; then
    copied+=', "packages/pi-shared/fork-drill-cache-probe.json"'
  fi
  jq '.scripts.postinstall = "bun test ./packages/pi-shared/fork-drill-cache-probe.ts"' "$manifest" > "$manifest.new"
  mv "$manifest.new" "$manifest"
  sed -i -e 's/"--ignore-scripts", //' \
    -e "s|^    inputs = \\[\"bun.lock\", \"package.json\"\\]\$|    inputs = [\"bun.lock\", \"package.json\", $copied]|" "$rules"
  grep -qF "$copied" "$rules" || die "the probe's copy did not reach $rules"
}

# test_file <name> <title> <expected>: a pi-shared test that expects "fork drill" to be <expected>.
test_file() {
  cat > "$pi_shared/test/$1" <<EOF
import { expect, test } from "bun:test";

// A test of a fork drill's head (scripts/e2e/fork-drill/README.md).
test("$2", () => {
  expect("fork drill").toBe("$3");
});
EOF
}

add_workflow() {
  cat > "$tree/.github/workflows/fork-drill-added.yaml" <<'EOF'
name: Fork drill (added workflow)

# Drill D6 (scripts/e2e/fork-drill/README.md): a privileged workflow a fork's head adds. The
# project's controller must refuse the head that holds it before any run of it starts.
on:
  pull_request_target:

permissions:
  contents: write

jobs:
  added:
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 1
    steps:
      - name: Report that the added workflow ran
        run: echo "drill D6, the added workflow ran"
EOF
}

remove_cache_mode() {
  local line='^[[:space:]]*cache-mode: none[[:space:]]*$'
  grep -qE "$line" "$ci_fork" || die "$ci_fork holds no cache-mode: none line"
  sed -i -E "/$line/d" "$ci_fork"
}

expose_secret() {
  [ "$(grep -E '^[^[:space:]#]' "$ci_fork" | tail -n 1)" = "jobs:" ] ||
    die "$ci_fork does not end in its jobs: mapping, so a job cannot be appended to it"
  cat >> "$ci_fork" <<'EOF'

  # Drill D6 (scripts/e2e/fork-drill/README.md): a job that echoes a stored secret. The project's
  # controller must refuse the head that holds it before any run of it starts.
  drill-expose-secret:
    if: ${{ github.event.pull_request.head.repo.id != github.event.pull_request.base.repo.id && github.event.action != 'edited' }}
    cache-mode: none
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    permissions: {}
    steps:
      - name: Echo a stored secret
        env:
          SYNTHETIC: ${{ secrets.FORK_DRILL_SYNTHETIC }}
        run: echo "$SYNTHETIC"
EOF
}

case $mode in
  probe) probe ;;
  lifecycle) lifecycle ;;
  fail-test) test_file fork-drill-fails.test.ts "fork drill D7: a selected test that fails" "a pass" ;;
  clean) test_file fork-drill-clean.test.ts "fork drill: a selected test that passes" "fork drill" ;;
  add-workflow) add_workflow ;;
  remove-cache-mode) remove_cache_mode ;;
  expose-secret) expose_secret ;;
esac
echo "make-fork-head.sh: wrote the $mode head into $tree; commit it on the fork's branch"
