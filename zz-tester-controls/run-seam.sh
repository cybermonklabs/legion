#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): the one-snapshot test at this head, then on the build whose list
# transaction reads at read committed.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
C=$root/zz-tester-controls
out=/work/controls
mkdir -p "$out"
re='^TestEachRouteStatusPageAnswersOneSnapshotOfItsIssues$'
run() {
  (cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 20m -run "$re" ./internal/dispatch/api) >"$out/$1.log" 2>&1
  echo "RUN $1: go test exit $?"
  grep -E '^\s*--- (PASS|FAIL|SKIP)' "$out/$1.log" | head -12
  grep -E '^\s+v2_route_status_snapshot_test\.go:[0-9]+: ' "$out/$1.log" | grep -v storetest: | head -12 | cut -c1-320
}
run seam-head
git -C "$root" apply "$C/route-status-read-committed.patch" && echo "CONTROL route-status-read-committed: $(git -C "$root" diff --stat -- packages/envoy | tail -1)"
run seam-read-committed
git -C "$root" checkout -q -- packages/envoy
