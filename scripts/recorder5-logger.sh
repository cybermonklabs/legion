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
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
out=/work/out/measure
mkdir -p "$out" || exit 1

keep() { # <name> <testlogs directory>
  local name=$1 dir=$2 n=0 raw=0
  mkdir -p "$out/$name"
  while IFS= read -r -d '' file; do
    local rel=${file#"$dir"/}
    mkdir -p "$out/$name/$(dirname "$rel")"
    cp "$file" "$out/$name/$rel"
    case $rel in *.jsonl) raw=$((raw + 1)) ;; *) n=$((n + 1)) ;; esac
  done < <(find "$dir" \( -name test.xml -o -path '*/test.outputs/reuse/*' \) -type f -print0)
  echo "PROBE $name: kept $n result files and $raw raw files"
}

for pair in "cistore //packages/envoy/internal/cistore:cistore_test packages/envoy/internal/cistore/cistore_test" \
  "api //packages/envoy/internal/dispatch/api:api_test packages/envoy/internal/dispatch/api/api_test"; do
  set -- $pair
  name=$1 label=$2 logs=bazel-testlogs/$3
  start=$SECONDS
  bazel test --config=ci --nocache_test_results --nozip_undeclared_test_outputs \
    --//bazel/go:record=true --local_test_jobs=3 -k "$label" > "$out/$name.log" 2>&1
  echo "PROBE $name: bazel test exit $? in $((SECONDS - start)) s"
  grep -E '^(INFO: Build completed|ERROR|Executed|//.* (FAILED|TIMEOUT))' "$out/$name.log" | cut -c1-300 | head -20
  if [ -d "$logs" ]; then keep "$name" "$logs"; else echo "PROBE UNKNOWN: no $logs, so $name kept nothing"; fi
done
find "$out" -name '*.jsonl' -exec gzip -9 {} +
echo "PROBE kept $(du -sh "$out" | cut -f1) in $out"
