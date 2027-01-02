#!/usr/bin/env bash
set -euo pipefail

if (( $# == 0 )); then
  printf 'Pass at least one top-level API test name.\n' >&2
  exit 2
fi
bazel=${BAZEL:-bazel}
targets=(//packages/envoy/internal/dispatch/api/tests/checks:checks_test_shard_{1..4})
commit=$(git rev-parse HEAD)
work=$(mktemp -d)
trap 'rm -f -- "$work/test.log"; rmdir -- "$work"' EXIT

for name in "$@"; do
  started=$SECONDS
  "$bazel" test --config=ci --nocache_test_results --test_output=all \
    "--build_metadata=COMMIT_SHA=$commit" --test_arg=-test.v "--test_arg=-test.run=^($name)\$" "${targets[@]}" 2>&1 | tee "$work/test.log"
  # rules_go runs the binary with -test.v=test2json, which puts U+0016 before each result line.
  if ! jq -Rse --arg line "--- PASS: $name (" '[split("\n")[] | ltrimstr("\u0016") | select(startswith($line))] | length == 1' "$work/test.log" >/dev/null; then
    printf 'Bazel did not report exactly one pass for %s across %s.\n' "$name" "${targets[*]}" >&2
    exit 1
  fi
  printf 'Bazel ran and passed %s in %d seconds\n' "$name" "$((SECONDS - started))"
done
