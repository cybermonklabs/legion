#!/usr/bin/env bash
# next6.sh <folder>: the four parts that ran out of time, again at the head, and then the whole run of the deletion. No run starts after 08:30Z.
d=$1 e=//packages/envoy/internal/dispatch
start() { [ "$(date -u +%H%M)" -lt 0830 ] || { echo "no start: it is $(date -u +%H:%MZ)"; exit 0; }; }
start
"$LEGION_REMOTE_TEST" --ref "$(cat "$d/n6.commit")" --bazel $e/store:store_down_files_3_test --bazel $e/store:store_down_files_5_test --bazel $e/store:store_down_files_10_test \
  --bazel $e/store:store_generated_sql_test --out "$d/four.log" > "$d/four.out" 2>&1
echo "the four: exit $? at $(date -u +%H:%MZ)"; grep -E '^//packages' "$d/four.log" | cut -c1-120
