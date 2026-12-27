#!/usr/bin/env bash
# Scratch probe, never merged: the whole message of one recompile that fails, and of the base's load.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
for t in //packages/envoy/internal/dispatch/accesslog:accesslog_test_inner //packages/envoy/internal/cipher/policy:policy_test_inner; do
  bazel build --config=ci --//bazel/go:record=true --output_groups=compilation_outputs "$t" > "$RUNNER_TEMP/one.log" 2>&1
  echo "PROBE $t exit $?"
  grep -v -E '^\[|^Analyzing|^Computing|^Loading' "$RUNNER_TEMP/one.log" | cut -c1-900 | head -60
done
git fetch -q --no-tags origin "$1" && git checkout -q "$1"
bazel aquery --config=ci --output=text "mnemonic('TestRunner', //packages/envoy/internal/cistore:cistore_test)" 2>&1 | grep -v ActionKey | cut -c1-600 | head -40
