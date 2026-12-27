#!/usr/bin/env bash
# Scratch probe, never merged: R1, a package that finds a file beside its own source with
# runtime.Caller. mergewindowtest does, and under //bazel/go:record it looked beside the rewritten
# copy and found nothing, so TestTheMergeBotDoesNotCarryAcceptanceAcrossAnOwnCommit failed with the
# setting on and passed with it off (run 20261227T011150Z-8b3aed1c858c-6ea9 shows the same break in
# api_test). This runs the test both ways, and the two rows that say which nogo each configuration
# takes.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
fixture=//packages/envoy/internal/dispatch/mergewindow/mergewindowtest:mergewindowtest_test
status=0

for setting in false true; do
  bazel test --config=ci --nocache_test_results --//bazel/go:record=$setting -k "$fixture" > "$RUNNER_TEMP/fixture-$setting.log" 2>&1
  echo "PROBE mergewindowtest with the setting $setting: exit $?"
  grep -E '^(//.*(PASSED|FAILED|TIMEOUT)|Executed|ERROR: .*(nogo|Validating))' "$RUNNER_TEMP/fixture-$setting.log" | cut -c1-200 | head -8
  grep -E 'origin\.sh|No such file or directory|--- FAIL' "$RUNNER_TEMP/fixture-$setting.log" | cut -c1-200 | head -5
  grep -qE '^//.* PASSED' "$RUNNER_TEMP/fixture-$setting.log" || status=1
done

for setting in false true; do
  echo "PROBE the nogo of record=$setting, read with cquery:"
  bazel cquery --config=ci --//bazel/go:record=$setting --output=label 'deps(//bazel/go:nogo, 1)' 2>/dev/null | sed 's/ (.*//' | sort -u | head -5
done
bazel test --config=ci --nocache_test_results //bazel/go:nogo_in_the_ordinary_configuration_test //bazel/go:nogo_in_the_recorded_configuration_test > "$RUNNER_TEMP/nogo.log" 2>&1
echo "PROBE the nogo rows: exit $?"
grep -E '^(//.*(PASSED|FAILED)|Executed|ERROR)' "$RUNNER_TEMP/nogo.log" | cut -c1-200 | head -8
grep -qE 'Executed 2 out of 2 tests: 2 tests pass' "$RUNNER_TEMP/nogo.log" || status=1

echo "PROBE verdict $status"
exit "$status"
