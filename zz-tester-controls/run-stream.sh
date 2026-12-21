#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): c-stream's clean-close control build, the head's read-once test,
# and the base's own statement buffers for the same listing in a tree at the merge base.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
C=$root/zz-tester-controls
api=packages/envoy/internal/dispatch/api
out=/work/stream
mkdir -p "$out"
run() { # name dir regex
  (cd "$2/packages/envoy" && DISPATCH_ISSUE_LIST_SCALE_TESTS=1 GOWORK=off go test -count=1 -v -timeout 50m -run "$3" ./internal/dispatch/api) >"$out/$1.log" 2>&1
  local rc=$?
  echo "RUN $1: go test exit $rc"
  grep -E '^\s*--- (PASS|FAIL|SKIP)' "$out/$1.log" | head -20
}
git -C "$root" apply "$C/stream-clean-close.patch" && echo "CONTROL stream-clean-close: $(git -C "$root" diff --stat -- packages/envoy | tail -1)"
run clean-close "$root" '^(TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault|TestABrokenScaleStreamEndsBeforeItsLastByte)$'
grep -E '^\s+issue_list_stream_test\.go:[0-9]+: ' "$out/clean-close.log" | head -10 | cut -c1-300
git -C "$root" checkout -q -- packages/envoy
run head-readonce "$root" '^TestAStreamedListingReadsTheListOnce$'
grep -E 'Scale\([0-9]+\)' "$out/head-readonce.log" | head -6
B=${RT_SECOND_ROOT:?}
echo "BASE TREE at $(git -C "$B" rev-parse HEAD)"
cp -- "$root/$api/issue_list_stream_test.go" "$B/$api/"
seams=$api/issue_list_stream_seams_test.go
{
  printf '// The base tree shim of issue_list_stream_seams_test.go: each seam sets nothing and answers false.\n\n'
  awk '/^func [A-Za-z0-9_]+\(.*\) bool \{$/ { print; print "\treturn false"; skip = 1; next }
    skip && /^}$/ { print; skip = 0; next }
    skip { next }
    { print }' "$root/$seams"
} >"$B/$seams"
seed=packages/envoy/internal/dispatch/store/storetest/issuelistseed
[ -e "$B/$seed" ] || cp -R -- "$root/$seed" "$B/$seed"
cp -- "$C/zz_base_listing_buffers_test.go" "$B/$api/"
run base-buffers "$B" '^TestZZBaseListingBuffers$'
grep -E 'BASE-(LISTING|STMT)' "$out/base-buffers.log" | cut -c1-400
grep -E '^# |cannot |undefined' "$out/base-buffers.log" | head -5
