#!/usr/bin/env bash
# Scratch probe, never merged: the Go tests of tools with and without the record setting.
# Under the setting the run crashed Bazel (exit 33, out of memory) in one invocation. This probe
# sizes the server's heap first, and where that still crashes it runs the same targets in batches,
# so the log says which of the two the setting needs.
set -uo pipefail
heap=${1:-36g}
batch=${2:-25}
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
echo "PROBE memory of the container: $(cat /sys/fs/cgroup/memory.max 2>/dev/null) bytes, heap ${heap}"

bazel query 'attr(tags, "go-case-cap", tests(//tools/...)) except attr(tags, "manual|external|requires-docker", tests(//tools/...))' 2>/dev/null | sort > "$RUNNER_TEMP/tools"
echo "PROBE Go tests of tools: $(wc -l < "$RUNNER_TEMP/tools")"
test -s "$RUNNER_TEMP/tools" || { echo "PROBE UNKNOWN: the query named no test"; exit 1; }

results() {
  grep -E '^//' "$1" | grep -oE '^//[^ ]+ +(\(cached\) )?(PASSED|FAILED TO BUILD|FAILED|TIMEOUT|NO STATUS|SKIPPED|FLAKY)' | sed 's/(cached) //;s/  */ /' | sort -u
}

run_whole() {
  local record=$1 log=$2
  bazel --host_jvm_args=-Xmx$heap test --config=ci --//bazel/go:record=$record -k --jobs=4 \
    --nozip_undeclared_test_outputs --target_pattern_file="$RUNNER_TEMP/tools" > "$log" 2>&1
  echo $?
}

for record in false true; do
  code=$(run_whole $record "$RUNNER_TEMP/tools-$record.log")
  echo "PROBE record=$record one invocation, sized: exit $code"
  grep -E '^Executed|^ERROR|OutOfMemory|crashed due to' "$RUNNER_TEMP/tools-$record.log" | cut -c1-300 | head -8
  if [ "$code" = 33 ] || [ "$code" = 70 ] || [ "$code" = 137 ]; then
    echo "PROBE record=$record sizing did not hold; batches of $batch"
    split -l "$batch" -d "$RUNNER_TEMP/tools" "$RUNNER_TEMP/batch-"
    : > "$RUNNER_TEMP/tools-$record.log"
    worst=0
    for part in "$RUNNER_TEMP"/batch-*; do
      bazel --host_jvm_args=-Xmx$heap test --config=ci --//bazel/go:record=$record -k --jobs=4 \
        --nozip_undeclared_test_outputs --target_pattern_file="$part" >> "$RUNNER_TEMP/tools-$record.log" 2>&1
      one=$?
      echo "PROBE   batch $(basename "$part") of $(wc -l < "$part") targets: exit $one"
      [ "$one" -gt "$worst" ] && worst=$one
      bazel shutdown > /dev/null 2>&1
    done
    echo "PROBE record=$record in batches: worst exit $worst"
    rm -f "$RUNNER_TEMP"/batch-*
  fi
  results "$RUNNER_TEMP/tools-$record.log" > "$RUNNER_TEMP/results-$record"
  cut -d' ' -f2- "$RUNNER_TEMP/results-$record" | sort | uniq -c
  grep -E '^//.*(FAILED|NO STATUS|TIMEOUT)' "$RUNNER_TEMP/tools-$record.log" | sed 's/  */ /g' | cut -c1-200 | sort -u | head -20
  bazel shutdown > /dev/null 2>&1
done

echo "PROBE results that differ under the setting"
diff "$RUNNER_TEMP/results-false" "$RUNNER_TEMP/results-true" && echo none
grep -hE 'wrote no raw file|case cap' "$RUNNER_TEMP/tools-true.log" | sort | uniq -c | head
logs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
echo "PROBE run files $(find -L "$logs/tools" -path '*reuse/run.json' 2>/dev/null | wc -l), by exit status:"
find -L "$logs/tools" -path '*reuse/run.json' -exec cat {} + 2>/dev/null | grep -o '"exit":[0-9]*' | sort | uniq -c
