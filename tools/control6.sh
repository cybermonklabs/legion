#!/usr/bin/env bash
# control6.sh <folder>: run the stall tests on the control, whose triggers are those of ed48b3d2. They have to fail.
d=$1 e=//packages/envoy/internal/dispatch
"$LEGION_REMOTE_TEST" --ref "$(cat "$d/k6.commit")" --bazel $e/mergewindow:mergewindow_test_shard_2 --bazel $e/store:store_test_shard_27 \
  --out "$d/k6.log" > "$d/k6.out" 2>&1
echo "control exit $? at $(date -u +%H:%MZ)"; tail -4 "$d/k6.out" | cut -c1-300
