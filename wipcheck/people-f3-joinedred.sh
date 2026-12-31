#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestLateCutCompletionLeavesCurrentAuthorityAlone|TestALostContactAndAFirstListReachTheOldPathByThePersonAlone)$' ./internal/login/people
people=$?
printf 'F3_MORE_PEOPLE_RED_EXIT %d\n' "$people"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALateAnswerIsNotJudgedByRightsFromBefore|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut)$' ./cmd/cipherd
joined=$?
printf 'F3_JOINED_RED_EXIT %d\n' "$joined"
[ "$people" = 0 ] && [ "$joined" = 0 ]
