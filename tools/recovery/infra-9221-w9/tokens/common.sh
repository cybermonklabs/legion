#!/usr/bin/env bash
set -euo pipefail
read -r base candidate tree patch_hash < "$1/source.tsv"
stage=$1
out=/work/w9-tokens-runtime
mkdir -p "$out"
trap 'status=$?; printf "DRIVER_EXIT=%s\n" "$status" | tee -a "$out/exit"; exit "$status"' EXIT
root=$PWD
test "$(git rev-parse HEAD)" = "$base"
git diff --quiet --exit-code HEAD --
printf '%s  %s\n' "$patch_hash" "$stage/tokens-consumer.patch" | sha256sum -c -
printf 'W9_BASE %s %s\n' "$base" "$(git rev-parse HEAD^{tree})" | tee "$out/base"

apply_candidate() {
  git apply --check --index --binary "$stage/tokens-consumer.patch"
  git apply --index --binary "$stage/tokens-consumer.patch"
  test "$(git write-tree)" = "$tree"
  test "$(git hash-object -t commit -w "$stage/proof.commit")" = "$candidate"
  test "$(git rev-parse "$candidate^{tree}")" = "$tree"
  git diff --quiet --exit-code "$candidate" --
  printf 'W9_BOUND %s %s %s %s\n' "$candidate" "$base" "$tree" "$patch_hash" | tee "$out/source"
}

check_candidate_unchanged() {
  test "$(git write-tree)" = "$tree"
  git diff --quiet --exit-code "$candidate" --
}
