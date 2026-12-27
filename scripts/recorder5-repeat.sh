#!/usr/bin/env bash
# Scratch probe, never merged: a shard whose two arms disagreed, run three times on each side, so
# that "flaky" or "the recorder's" is read and not guessed. Each run is its own invocation with
# cached results off, and each arm's three verdicts are printed whole.
#
# Usage: recorder5-repeat.sh <label>...
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
work=$RUNNER_TEMP/repeat
mkdir -p "$work"
status=0
[ "$#" -gt 0 ] || { echo "PROBE UNKNOWN: no label was given, so nothing was run"; exit 1; }
echo "PROBE labels: $*"

for label in "$@"; do
  name=${label##*:}
  for setting in false true; do
    verdicts=""
    for attempt in 1 2 3; do
      bazel test --config=ci --nocache_test_results "--//bazel/go:record=$setting" "$label" \
        > "$work/$name.$setting.$attempt.log" 2>&1
      code=$?
      got=$(grep -oE '^//\S+ +(PASSED|FAILED|TIMEOUT|FLAKY)' "$work/$name.$setting.$attempt.log" | awk '{print $2}' | head -1)
      [ -n "$got" ] || got="NO RESULT (bazel exit $code)"
      verdicts="$verdicts $got"
      # What each failing attempt said, whole: the test names it reported failed.
      if [ "$got" != PASSED ]; then
        echo "PROBE   $name record=$setting attempt $attempt said:"
        grep -E -- '^\s*--- (FAIL|SKIP)|^(FAIL|ERROR|panic)|DATA RACE|signal|timed out' "$work/$name.$setting.$attempt.log" | cut -c1-240 | sort -u | head -20
        # The shard's own log, which --test_output=errors does not always reach the client: the
        # tests it reported failed, and the last lines before the end.
        shard=$(bazel info --config=ci bazel-testlogs 2>/dev/null)/${label#//}
        shard=${shard/:/\/}/test.log
        if [ -f "$shard" ]; then
          echo "PROBE   its test.log names:"
          grep -E -- '^\s*--- (FAIL|SKIP)|^(FAIL|ok|panic)|DATA RACE' "$shard" | cut -c1-240 | sort -u | head -20
          echo "PROBE   and ends:"
          tail -25 "$shard" | cut -c1-240
        else
          echo "PROBE   no test.log at $shard"
        fi
      fi
    done
    echo "PROBE $name record=$setting:$verdicts"
    printf '%s\n' "$verdicts" > "$work/$name.$setting.verdicts"
  done
  off=$(cat "$work/$name.false.verdicts")
  on=$(cat "$work/$name.true.verdicts")
  case "$off|$on" in
  *FAIL*\|*FAIL*) say="fails on both sides" ;;
  *FAIL*\|*) say="fails only with the setting off, so it is not the recorder's" ;;
  *\|*FAIL*) say="fails only with the setting on: THE RECORDER'S" ; status=1 ;;
  *) say="passes three times each way" ;;
  esac
  case "$off" in *PASSED*FAIL* | *FAIL*PASSED*) say="$say, and its three runs on one side disagree: flaky" ;; esac
  case "$on" in *PASSED*FAIL* | *FAIL*PASSED*) say="$say, and its three recorded runs disagree: flaky" ;; esac
  echo "PROBE $name: $say"
done
echo "PROBE verdict $status"
exit "$status"
