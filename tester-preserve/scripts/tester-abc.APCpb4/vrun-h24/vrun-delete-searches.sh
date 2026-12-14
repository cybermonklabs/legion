#!/usr/bin/env bash
# v-run-delete searches (1)-(7), verbatim from the check's run text (v93), at B (merge base) and H (head).
# Usage: vrun-delete-searches.sh <repo> <base> <head>
set -u
R=${1:?repo} B=${2:?base} H=${3:?head}
g() { git -C "$R" grep "$@" || true; }
echo "MERGE_BASE $(git -C "$R" merge-base "$B" "$H")"
echo "HEAD $H TREE $(git -C "$R" rev-parse "$H^{tree}")"
S1='func (\([^)]*\) )?(scopeOfRow|PhaseRowOf|WorkerClaim|WorkerClaimOf|ReadWorkerClaim|WorkerAt|StepOfAgent|PhaseHolds|RoleFor|LeftBy|Of|ScopeWorker|claimNamed|WorkerClaimOfRow|StepWorkerAt|PlaceClaim|RunsAsAgent|StepOfClaimAgent)\('
for at in BASE HEAD; do
  c=$B; [ "$at" = HEAD ] && c=$H
  echo "=== v-run-delete (1) at $at ==="
  g -n -E "$S1" "$c" -- packages/daemon/internal/record/ packages/daemon/internal/workflow/ packages/daemon/internal/phase/ ':!*_test.go'
done
for at in BASE HEAD; do
  c=$B; [ "$at" = HEAD ] && c=$H
  echo "=== v-run-delete (2) at $at ==="
  g -n -E '^[[:space:]]+ViewTask[[:space:]]' "$c" -- packages/daemon/internal/record/record.go
done
for at in BASE HEAD; do
  c=$B; [ "$at" = HEAD ] && c=$H
  echo "=== v-run-delete (3) at $at ==="
  g -n 'function completedPhase' "$c" -- packages/pi-shared/src/
done
echo "=== v-run-delete (4) issue-only PullRequest / PullRequestRow callers at BASE ==="
g -n -E '\.(PullRequest|PullRequestRow)\(ctx, tx, (stored\.Key|issue|issue\.Key)\)' "$B" -- packages/daemon ':!*_test.go'
echo "=== v-run-delete (4) issue-only PullRequest / PullRequestRow callers at HEAD ==="
g -n -E '\.(PullRequest|PullRequestRow)\(ctx, tx, (stored\.Key|issue|issue\.Key)\)' "$H" -- packages/daemon ':!*_test.go'
echo "=== v-run-delete (4) PhaseHolds count at BASE ==="
g -c 'PhaseHolds' "$B" -- packages/daemon ':!*_test.go' | awk -F: '{s+=$NF} END {print s+0}'
echo "=== v-run-delete (4) PhaseHolds at HEAD ==="
g -n 'PhaseHolds' "$H" -- packages/daemon ':!*_test.go'
echo "=== v-run-delete (5) deleted test files at BASE vs HEAD ==="
for f in packages/daemon/internal/textcheck/pull_request_readers_test.go packages/daemon/internal/textcheck/role_for_readers_test.go packages/daemon/internal/textcheck/running_steps_readers_test.go packages/daemon/internal/textcheck/news_ledger_test.go packages/daemon/internal/daemon/decision_senders_test.go; do
  b=NO; h=NO
  git -C "$R" cat-file -e "$B:$f" 2>/dev/null && b=YES
  git -C "$R" cat-file -e "$H:$f" 2>/dev/null && h=YES
  echo "$f B=$b H=$h"
done
echo "=== v-run-delete (6) StepRef/TaskID constructions at HEAD ==="
g -n -E '(StepRef|TaskID)[[:space:]]*[{(]' "$H" -- packages/daemon ':!*_test.go'
echo "=== v-run-delete (7) issues merge columns at HEAD ==="
g -n -E 'merge_(number|head|sha|base|repo)|merged_at' "$H" -- packages/daemon/internal/record/ ':!*_test.go' ':!*/migrations/*'
echo "=== v-run-delete (7) NextChangeFollows at HEAD ==="
g -n -E '\.NextChangeFollows([[:space:]]*,[^=]*)?[[:space:]]*\+?=([^=]|$)' "$H" -- 'packages/daemon/*.go' ':!*_test.go'
echo "=== v-run-delete (7) ChildrenWait at HEAD ==="
g -n -E '\.ChildrenWait[[:space:]]*=' "$H" -- 'packages/daemon/*.go' ':!*_test.go'
echo "=== SEARCHES-DONE ==="
