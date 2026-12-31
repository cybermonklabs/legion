#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 40s -run '^(TestTheFollowerHoldsNoDatabaseLockWhileItAsks|TestAQuestionThatHangsLeavesTimeForTheNextOne|TestTheFollowerTellsAFailureOnceAndItsEndOnce)$' ./internal/login/people
rc=$?
printf 'F4B_ADDED_RED_EXIT %d\n' "$rc"
exit "$rc"
