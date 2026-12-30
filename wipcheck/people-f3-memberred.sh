#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestEachConnectionCarriesItsOwnMemberKind|TestALateAnswerIsNotJudgedByRightsFromBefore)$' ./internal/login/people ./cmd/cipherd
rc=$?
printf 'F3_MEMBER_LABEL_RED_EXIT %d\n' "$rc"
exit "$rc"
