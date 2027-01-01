#!/usr/bin/env bash
set -euo pipefail

if (( $# == 0 )); then
  printf 'Pass at least one top-level API test name.\n' >&2
  exit 2
fi
bazel=${BAZEL:-bazel}
# Given a test's name, one shard picks it from the whole package (bazel/go/wrapper.sh).
target=//packages/envoy/internal/dispatch/api/tests/checks:checks_test_shard_1
commit=$(git rev-parse HEAD)
work=$(mktemp -d)
trap 'rm -f -- "$work/test.log"; rmdir -- "$work"' EXIT

for name in "$@"; do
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
