#!/usr/bin/env bash
# people-restorelog.sh [FAULT...]: the two restore commands: both vets, their tests on the code from before (red) and now, the changed packages, and the named faults
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'RLOG_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
printf 'RLOG_HEAD %s\n' "$(git rev-parse HEAD)"
small='./internal/cipher/config/ ./internal/cipher/enroll/ ./internal/cipher/ends/ ./internal/cipher/logindb/ ./internal/cipher/oauthstore/ ./internal/cipher/store/ ./internal/cipher/store/serviceends/ ./internal/cipher/identity/... ./internal/cipher/api/'
go -C packages/envoy vet ./cmd/cipherd/ $small; report VET_none $?
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/ $small; report VET_testhooks $?
N='^(TestEndRestoredRights.*|TestARestoredBackupGivesNoRight|TestTheCommandEndsWhatItWaitedForAtTheDatabasesOwnLevel|TestReconcileServiceEnds.*|TestEachDatabaseGetsTheEndsOfTheOther|TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished|TestStoredEndsAcrossCopiesAndRestores|TestACopyThatStopsLogsHowManyActLinesItWrote)$'
M='^(TestTheEndRouteAcrossTwoDatabases|Test[A-Za-z0-9_]*(Boot|Stop|Drain|Signal|Shutdown|Detached|LoginDatabase|Activat|Outage)[A-Za-z0-9_]*)$'
o=$(mktemp)
show() { grep -E '^\s*--- FAIL|^panic|_test\.go:[0-9]+: ' "$o" | grep -vE '> (CONNECT|GET|POST|PUT|DELETE)|SCRATCH' | cut -c1-900; echo '-- the end of the output:'; grep -vE '^=== |> (CONNECT|GET|POST|PUT|DELETE)|< |"severity"' "$o" | cut -c1-900 | tail -"$1"; }
if [ -n "${RLOG_RED:-}" ]; then
  git cat-file -e "$RLOG_RED^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$RLOG_RED"
  d=$(mktemp -d); git worktree add -q --detach "$d" HEAD
  (cd "$d" && git checkout -q "$RLOG_RED" -- $(git diff --name-only --diff-filter=M "$RLOG_RED" HEAD -- 'packages/envoy/*.go' | grep -v _test.go) \
    && printf 'package main\n\nimport "github.com/sjawhar/envoy/internal/cipher/enroll"\n\ntype logSinceBackup = []enroll.RevokedKey\n\nconst endOfTheLogReason = "red"\n' > packages/envoy/cmd/cipherd/red.go)
  go -C "$d/packages/envoy" test -tags testhooks -count=1 -v -timeout 6m -run "$N" ./cmd/cipherd/ > "$o" 2>&1; echo "RLOG_RED_EXIT $? (1 is wanted)"
  grep -E '^\s*--- (FAIL|PASS)|^(ok|FAIL|panic)|\.go:[0-9]+:[0-9]+: ' "$o" | cut -c1-200 | head -90
fi
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 6m -run "$N" ./cmd/cipherd/ > "$o" 2>&1; rc=$?
if [ "$rc" = 0 ]; then grep -E '^\s*--- |^(ok|FAIL)' "$o"; else show 140; fi
grep -A40 'the command printed:' "$o" | head -40
report FIRST "$rc"
if [ -n "${RLOG_STOP:-}" ]; then
  go -C packages/envoy test -tags testhooks -count=1 -v -timeout 12m -run "$M" ./cmd/cipherd/ > "$o" 2>&1; sr=$?
  if [ "$sr" = 0 ]; then grep -E '^--- |^(ok|FAIL)' "$o"; else show 140; fi; report STOP "$sr"
fi
go -C packages/envoy test -count=1 -timeout 9m $small > "$o" 2>&1; er=$?; grep -E '^(ok|FAIL|panic)|--- FAIL|_test\.go:[0-9]+: |Error: ' "$o" | cut -c1-400 | tail -40; report SMALL "$er"
if [ "$rc" = 0 ] && [ -n "${RLOG_FOUR:-}" ]; then
  go -C packages/envoy test -tags testhooks -count=4 -timeout 12m -run "$N" ./cmd/cipherd/ > "$o" 2>&1; rc=$?; [ "$rc" = 0 ] && grep -E '^(ok|FAIL)' "$o" || show 80; report FOUR "$rc"
fi
if [ "$rc" = 0 ] && [ $# != 0 ]; then bash wipcheck/people-restore-why.sh "$@"; report FAULTS $?; fi
printf 'RLOG_EXIT %d\n' "$bad"; exit "$bad"
