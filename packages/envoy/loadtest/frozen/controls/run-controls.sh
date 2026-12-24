#!/usr/bin/env bash
# run-controls.sh <workspace>: each control's patch applied to the c-shaped harness in <workspace>,
# the one test it must fail run alone, and the file put back byte for byte (checked) before the
# next. Prints one CONTROL line each: the test's result under the control, which must be FAIL.
set -uo pipefail
ws=${1:?usage: run-controls.sh <workspace>}
here=$(cd "$(dirname "$0")" && pwd)
pkg=$ws/packages/envoy/loadtest
status=0
for c in "ctl1-one-stream.patch cshaped.go TestCshapedSplitDrawsTheWholeOrder" \
  "ctl2-jobs-own-m.patch cshaped_split.go TestCshapedJudgeSplitUsesTheChecksM" \
  "ctl3-judge-what-is-given.patch cshaped_split.go TestCshapedJudgeSplitNeedsEveryPart" \
  "ctl4-every-record-part-stored.patch cshaped/cshaped-v26.sh TestCshapedScriptSplitPart" \
  "ctl5-wrong-cpu-goes-on.patch cshaped/cshaped-v26.sh TestCshapedScriptPlaceCPU" \
  "ctl6-sweep-cut-unread.patch cshaped/cshaped-v26.sh TestCshapedScriptSweepVerdictReadsCut" \
  "ctl7-version-read-head-only.patch cshaped/cshaped-v26.sh TestCshapedScriptWarmupReadsVersionsOnceEachSide"; do
  read -r patch file test <<< "$c"
  cp "$pkg/$file" "$here/$patch.orig"
  if ! patch -s -p1 -d "$pkg" < "$here/$patch"; then
    echo "CONTROL $patch does not apply"
    status=1
    continue
  fi
  (cd "$ws/packages/envoy" && flock /legion/scratch/tmp/i7290/build.lock env GOFLAGS=-p=2 GOMAXPROCS=2 \
    go test ./loadtest -run "^$test\$" -count=1) > "$here/$patch.out" 2>&1
  rc=$?
  cp "$here/$patch.orig" "$pkg/$file"
  cmp -s "$here/$patch.orig" "$pkg/$file" || { echo "CONTROL $patch: $file NOT PUT BACK"; exit 2; }
  rm "$here/$patch.orig"
  if [ "$rc" != 0 ] && grep -q -- "--- FAIL: $test" "$here/$patch.out"; then
    echo "CONTROL $patch $test FAIL as it must: $(grep -m2 -E '_test.go:[0-9]+:' "$here/$patch.out" | sed 's/^ *//' | cut -c1-260 | paste -sd'|')"
  else
    echo "CONTROL $patch $test DID NOT FAIL (exit $rc): $(grep -E -- '^(--- |ok|FAIL)' "$here/$patch.out" | paste -sd' ' | cut -c1-200)"
    status=1
  fi
done
exit $status
