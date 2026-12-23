#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): each named control build of c-filters, one at a time, on this
# tree's parent commit: apply its patch to packages/envoy, run the c-filters api tests that read
# what it breaks, report, restore.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
C=$root/zz-tester-controls
out=/work/controls
mkdir -p "$out"
re='^(TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead|TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead|TestTheChangedAfterFilterAnswersEachIssueChangedAfterTheCursor|TestEachV2IssueFilterReadsOnlyItsOwnRows|TestEachReaderResolvesPriorityAndAdvancesByItsCutChain|TestTheKeyFilterAnswersExactlyTheReadableIssuesItNames|TestEachRouteStatusPageAnswersOneSnapshotOfItsIssues)$'
for name in "$@"; do
  git -C "$root" checkout -q -- packages/envoy
  if ! git -C "$root" apply "$C/$name.patch"; then
    echo "CONTROL $name: the patch did not apply"
    continue
  fi
  echo "CONTROL $name: $(git -C "$root" diff --stat -- packages/envoy | tail -1)"
  (cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 30m -run "$re" ./internal/dispatch/api) >"$out/$name.log" 2>&1
  rc=$?
  echo "CONTROL $name: go test exit $rc; $(grep -cE '^\s*--- FAIL' "$out/$name.log") FAIL lines; build failed: $(grep -cE '\[build failed\]|^# ' "$out/$name.log")"
  grep -E '^--- FAIL' "$out/$name.log" | head -8
  grep -E '^\s+[a-z_0-9]+_test\.go:[0-9]+: ' "$out/$name.log" | grep -vE 'storetest:|all-visible|cloned from|seeded' | head -6 | cut -c1-320
  grep -E '^# |cannot |undefined' "$out/$name.log" | head -5
done
git -C "$root" checkout -q -- packages/envoy
