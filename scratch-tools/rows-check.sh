#!/usr/bin/env bash
# Scratch (INFRA-8856 c-cases-kept): the browser row-count reader of ci.yaml's ci-ok
# (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts, as ci-ok-browser-rows.sh runs it)
# on one ci.yaml run's test-browser records, then the same with one alone target's rows file
# removed from its leg's records, which must fail.
#   rows-check.sh <run id> <work dir>
set -uo pipefail
run=$1 work=$2
repo=/legion/workspaces/cybermonklabs/legion/infra-8856
rm -rf "$work" && mkdir -p "$work/records"
gh run download "$run" -R cybermonklabs/legion -n ci-targets -D "$work/targets" > /dev/null
for name in $(gh api "repos/cybermonklabs/legion/actions/runs/$run/artifacts?per_page=100" \
  --jq '.artifacts[] | select(.expired | not) | .name' | grep '^bazel-bep-test-browser-'); do
  gh run download "$run" -R cybermonklabs/legion -n "$name" -D "$work/records/$name" > /dev/null
done
echo "== the records' alone targets, side, BEP status and cache:"
for bep in "$work"/records/*/ordinary/bep.json; do
  jq -r 'select(.id.testResult) | select(.id.testResult.label | test("alone|bus")) |
    "\(.id.testResult.label) \(.testResult.status) cachedRemotely=\(.testResult.executionInfo.cachedRemotely // false)"' "$bep"
done
(cd "$repo" && bun packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts \
  --expected "$work/targets/browser-expected.json" --records "$work/records")
echo "reader exit=$?"
rows=$(find "$work/records" -path '*ordinary/testlogs/packages/dispatch/e2e_chromium_bus/test.outputs/rows/alone-chromium-bus.txt' | head -1)
echo "== control: without $rows"
rm -f "$rows"
(cd "$repo" && bun packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts \
  --expected "$work/targets/browser-expected.json" --records "$work/records")
echo "control reader exit=$?"
