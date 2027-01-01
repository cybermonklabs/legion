#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestLateCutCompletionLeavesCurrentAuthorityAlone|TestPredicateCutLeavesStaticUsersAndNewerConnectionsAlone)$' ./internal/login/people ./internal/cipher/closer
rc=$?
printf 'F3_STEP2_RED_EXIT %d\n' "$rc"
exit "$rc"
