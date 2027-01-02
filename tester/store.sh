#!/bin/bash
d=$TMPDIR/test10507-small-rows; ref=$1
exec 9> "$d/packing.lock"; flock 9
set -o pipefail
"$LEGION_REMOTE_TEST" --ref "$ref" --bazel //packages/envoy/internal/dispatch/store:store_test --deadline 7200 --out "$d/store-${ref:0:8}.log" --tail 60 2>&1 9>&- | while IFS= read -r line; do
  printf '%s\n' "$line"
  case $line in *"job builds/"*|*refused*) flock -u 9 ;; esac
done
