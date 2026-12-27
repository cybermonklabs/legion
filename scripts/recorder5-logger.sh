#!/usr/bin/env bash
# Scratch probe, never merged: condition 6 of the architect's logger ruling. It runs cistore_test
# and api_test recorded, and keeps what says, per test, how long it took and which declarations it
# ran. The join that decides which of those declarations reach a program start, an undeclared dial
# or another read Go's test logger cannot see is made outside the Job, on the files this keeps.
#
#   reuse/raw/*.jsonl   per process: one line per package with its declarations, one per test with
#                       the ids it ran. bazel/go/wrapper.sh writes them under the test's undeclared
#                       outputs, which --nozip_undeclared_test_outputs leaves as a directory.
#   test.xml            per test: its name and its seconds.
#
# The first attempt (run 20261227T011150Z-8b3aed1c858c-6ea9) kept nothing: it looked for the logs
# under the workspace's bazel-testlogs symbolic link, which --config=ci does not make. The path
# comes from bazel info now, and a run that keeps no file for a target that ran is a failure.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
# Under the test user, and without --artifacts, /work/out is root's: the run keeps its files in
# the temporary directory the runner gives it and the Job's log carries the table.
out=${RUNNER_TEMP:-/tmp}/measure
mkdir -p "$out" || exit 1
testlogs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
echo "PROBE bazel-testlogs: ${testlogs:-none}"
# The directory itself is made by the first test that runs, so only its name is read here.
case $testlogs in /*/testlogs) ;; *) echo "PROBE UNKNOWN: bazel info names no test log directory"; exit 1 ;; esac
status=0

keep() { # <name> <testlogs directory>
  local name=$1 dir=$2 xml=0 raw=0 rel
  mkdir -p "$out/$name"
  while IFS= read -r -d '' file; do
    rel=${file#"$dir"/}
    mkdir -p "$out/$name/$(dirname "$rel")"
    cp "$file" "$out/$name/$rel"
    case $rel in *.jsonl) raw=$((raw + 1)) ;; *) xml=$((xml + 1)) ;; esac
  done < <(find "$dir" \( -name test.xml -o -path '*/test.outputs/reuse/*' \) -type f -print0)
  echo "PROBE $name: kept $xml result files and $raw raw files"
  [ "$raw" -gt 0 ] || { echo "PROBE UNKNOWN: $name kept no raw file, so no test named what it ran"; status=1; }
}

# Each shard of a wrapped go_test is a target of its own (<name>_shard_<n>, test_pipeline.bzl:33),
# so naming the target alone runs shard 1 and no other, which is what the first attempt did.
for pair in "cistore //packages/envoy/internal/cistore cistore_test packages/envoy/internal/cistore" \
  "api //packages/envoy/internal/dispatch/api api_test packages/envoy/internal/dispatch/api"; do
  set -- $pair
  name=$1 package=$2 target=$3 logs=$testlogs/$4
  bazel query "filter(\"^$package:${target}(_shard_[0-9]+)?$\", $package:all)" 2>/dev/null | sort > "$RUNNER_TEMP/$name.shards"
  echo "PROBE $name: $(wc -l < "$RUNNER_TEMP/$name.shards") shard targets"
  [ -s "$RUNNER_TEMP/$name.shards" ] || { echo "PROBE UNKNOWN: the query named no shard of $package:$target"; status=1; continue; }
  start=$SECONDS
  bazel test --config=ci --nocache_test_results --nozip_undeclared_test_outputs \
    --//bazel/go:record=true --local_test_jobs=3 -k --target_pattern_file="$RUNNER_TEMP/$name.shards" > "$out/$name.log" 2>&1
  code=$?
  # The marks are kept before the other arm runs: the setting is a flag of the default
  # configuration, so both arms write the same test log directory and the second would overwrite
  # the first's undeclared outputs. Run 20261227T024835Z-dc677c38bad2-1c5e kept nothing for that.
  if [ -d "$logs" ]; then keep "$name" "$logs"; else echo "PROBE UNKNOWN: no $logs, so $name kept nothing"; status=1; fi
  # The same shards with the setting off, so a failure the recorder causes is told from one it does not.
  bazel test --config=ci --nocache_test_results -k --target_pattern_file="$RUNNER_TEMP/$name.shards" > "$out/$name-plain.log" 2>&1
  echo "PROBE $name: bazel test with the setting off exit $?"
  grep -E "^Executed" "$out/$name-plain.log" | cut -c1-200 | head -4
  # Each arm's verdict per shard, whole: a shard is read only where both arms pass it, since a
  # shard that fails on either side has run a different set of tests from the other.
  for arm in "" -plain; do
    grep -E '^//\S+ +(PASSED|FAILED|TIMEOUT|FLAKY)' "$out/$name$arm.log" | awk '{print $1, $2}' | sort > "$out/$name$arm.verdicts"
  done
  join "$out/$name.verdicts" "$out/$name-plain.verdicts" > "$out/$name.both"
  awk '$2 == "PASSED" && $3 == "PASSED" {print $1}' "$out/$name.both" | sed 's|.*:||' > "$out/$name.kept"
  echo "PROBE $name: $(wc -l < "$out/$name.verdicts") shards recorded, $(wc -l < "$out/$name-plain.verdicts") plain, $(wc -l < "$out/$name.kept") pass both ways"
  echo "PROBE $name: every shard whose two arms differ, or that fails both ways:"
  awk '$2 != "PASSED" || $3 != "PASSED" {printf "  %-70s recorded %s, plain %s\n", $1, $2, $3}' "$out/$name.both"
  echo "PROBE $name: bazel test exit $code in $((SECONDS - start)) s"
  grep -E '^(INFO: Build completed|ERROR|Executed)' "$out/$name.log" | cut -c1-300 | head -8
  if [ "$code" -ne 0 ]; then
    status=1
    echo "PROBE $name: what the run says it ran into"
    grep -E '^(FAIL|---|ok|panic|.*\.go:[0-9]+:|.*service.*)' "$out/$name.log" | cut -c1-300 | head -40
  fi
done
for name in cistore api; do
  if [ -d "$out/$name" ]; then python3 scripts/recorder5-join.py "$name" "$out/$name" "$out/$name.kept" || status=1; fi
done
find "$out" -name '*.jsonl' -exec gzip -9 {} +
echo "PROBE kept $(du -sh "$out" | cut -f1) in $out, verdict $status"
exit "$status"
