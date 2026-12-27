#!/usr/bin/env bash
# Scratch probe, never merged: the two Go tests of tools that the record setting changes.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
noise='^\[|^Analyzing|^Computing|^Loading|^INFO: (Repo|Build Event|Invocation)'
hook=//tools/reusego/rechook:rechook_test_inner
nested=//tools/models/internal/runner:runner_nested_command_test

for setting in false true; do
  echo "PROBE == the hook's own test binary, record=$setting"
  bazel build --config=ci --//bazel/go:record=$setting "$hook" > "$RUNNER_TEMP/hook-$setting.log" 2>&1
  echo "PROBE exit $?"
  grep -v -E "$noise" "$RUNNER_TEMP/hook-$setting.log" | cut -c1-500 | tail -40
done
echo "PROBE what the hook's test binary links under the setting"
bazel cquery --config=ci --//bazel/go:record=true "deps($hook, 2)" 2>/dev/null | cut -c1-160 | sort | head -30

for setting in false true; do
  echo "PROBE == the nested model command, record=$setting"
  bazel test --config=ci --//bazel/go:record=$setting --test_output=errors --nocache_test_results "$nested" > "$RUNNER_TEMP/nested-$setting.log" 2>&1
  echo "PROBE exit $?"
  grep -v -E "$noise" "$RUNNER_TEMP/nested-$setting.log" | cut -c1-500 | tail -60
done
