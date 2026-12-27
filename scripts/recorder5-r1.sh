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

run() { # <arm> <setting> <wanted: PASSED or FAILED>
  bazel test --config=ci --nocache_test_results --test_output=all --//bazel/go:record=$2 "$fixture" > "$RUNNER_TEMP/$1.log" 2>&1
  echo "PROBE arm $1: exit $?"
  grep -E '^(//.*(PASSED|FAILED|TIMEOUT)|Executed)' "$RUNNER_TEMP/$1.log" | cut -c1-200 | head -4
  # The first error whole: its own line and what the tool under it printed.
  grep -m1 -A25 -E '^ERROR' "$RUNNER_TEMP/$1.log" | cut -c1-400
  grep -E -- '--- FAIL|origin\.sh: No such' "$RUNNER_TEMP/$1.log" | cut -c1-300 | head -6
  grep -qE "^//.* $3 in " "$RUNNER_TEMP/$1.log" || { echo "PROBE arm $1: wanted $3"; status=1; }
}
run off false PASSED
run on true PASSED
grep -q 'located(o.Out, s.path, data)' tools/reusego/rewrite/rewrite.go || { echo "PROBE UNKNOWN: the control does not apply"; exit 1; }
sed -i 's/located(o.Out, s.path, data)/data/' tools/reusego/rewrite/rewrite.go
run on-without-the-fix true FAILED
git checkout -- tools/reusego/rewrite/rewrite.go

for setting in false true; do
  echo "PROBE the nogo of record=$setting, read with cquery:"
  bazel cquery --config=ci --//bazel/go:record=$setting --output=label 'deps(//bazel/go:nogo, 1)' 2>/dev/null | sed 's/ (.*//' | sort -u | head -5
done
bazel test --config=ci --nocache_test_results //bazel/go:nogo_in_the_ordinary_configuration_test \
  //bazel/go:nogo_in_the_recorded_configuration_test //tools/reusego/rewrite:rewrite_test //:gazelle_test > "$RUNNER_TEMP/nogo.log" 2>&1
echo "PROBE the nogo rows, the rewriter's own tests and gazelle: exit $?"
grep -E '^(//.*(PASSED|FAILED)|Executed|ERROR)' "$RUNNER_TEMP/nogo.log" | cut -c1-200 | head -8
# What a failing one of them said, which --test_output=errors puts in this log.
grep -B2 -A40 -E '^(FAIL|=+ Test output for)' "$RUNNER_TEMP/nogo.log" | cut -c1-300 | head -60
grep -qE 'Executed 4 out of 4 tests: 4 tests pass' "$RUNNER_TEMP/nogo.log" || status=1

echo "PROBE verdict $status"
exit "$status"
