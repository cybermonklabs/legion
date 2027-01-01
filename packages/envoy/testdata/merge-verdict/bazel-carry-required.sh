#!/usr/bin/env bash
set -euo pipefail

if (( $# == 0 )); then
  printf 'Pass at least one top-level API test name.\n' >&2
  exit 2
fi
bazel=${BAZEL:-bazel}
package=packages/envoy/internal/dispatch/api/tests/checks
label=//$package:checks_test
commit=$(git rev-parse HEAD)
work=$(mktemp -d)
trap 'rm -f -- "$work/targets" "$work/declared" "$work/list.log" "$work/test.log"; rmdir -- "$work"' EXIT

started=$SECONDS
"$bazel" query --output=label "filter('^${label}(_shard_[0-9]+)?$', //$package:all)" >"$work/targets"
printf 'Bazel query took %d seconds\n' "$((SECONDS - started))"
shards=$(wc -l <"$work/targets")
if (( shards == 0 )); then
  printf 'No API test shards were found.\n' >&2
  exit 1
fi

# rules_go partitions top-level tests by position in the compiled list.
started=$SECONDS
GO_TEST_WRAP=0 env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
  "$bazel" run --config=ci "${label}_inner" -- -test.list '^Test' >"$work/declared" 2>"$work/list.log" || {
  cat "$work/list.log" >&2
  exit 1
}
printf 'Bazel compiled test listing took %d seconds\n' "$((SECONDS - started))"
for name in "$@"; do
  index=$(jq -Rse --arg name "$name" '
    [split("\n")[] | select(test("^Test[A-Za-z0-9_]+$"))] | to_entries |
    map(select(.value == $name)) | if length == 1 then .[0].key else error("missing or repeated \($name)") end
  ' "$work/declared")
  shard=$((index % shards))
  target=$label
  if (( shard != 0 )); then target=${label}_shard_$((shard + 1)); fi
  printf 'Declared position %d: %s runs on %s\n' "$index" "$name" "$target"
  started=$SECONDS
  "$bazel" test --config=ci --nocache_test_results --test_output=all \
    "--build_metadata=COMMIT_SHA=$commit" --test_arg=-test.v "--test_arg=-test.run=^($name)\$" "$target" 2>&1 | tee "$work/test.log"
  # rules_go runs the binary with -test.v=test2json, which puts U+0016 before each result line.
  if ! jq -Rse --arg line "--- PASS: $name (" 'any(split("\n")[]; ltrimstr("\u0016") | startswith($line))' "$work/test.log" >/dev/null; then
    printf 'Bazel reported no pass for %s on %s.\n' "$name" "$target" >&2
    exit 1
  fi
  printf 'Bazel ran and passed %s in %d seconds\n' "$name" "$((SECONDS - started))"
done
