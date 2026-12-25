#!/usr/bin/env bash
set -u
ROOT=$(pwd)
cd "$ROOT/packages/envoy" || exit 70
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
step() { local name=$1; shift; echo "=== STEP $name: $*"; local s; s=$(date +%s); "$@"; local rc=$?; echo "=== END $name exit=$rc secs=$(( $(date +%s)-s ))"; }
mut() { local name=$1; shift; if ! git -C "$ROOT" apply "$ROOT/tester-mutants/$name.patch"; then echo "=== APPLY FAILED $name"; return; fi; step "$name" "$@"; git -C "$ROOT" apply -R "$ROOT/tester-mutants/$name.patch" || { echo "=== REVERT FAILED $name"; exit 71; }; }
gt() { go test -count=1 -v -timeout 1200s "$@"; }

mut m14b-cichecks-failedreads gt ./internal/dispatch/cichecks ./internal/dispatch/api -run '^(TestANameAGapTouchesReadsUnreadAndNoOtherName|TestAFailedReadOfGitHubTheRecordHoldsIsTheCauseOfTheUnreadItLeaves)$'
echo "=== DONE"
