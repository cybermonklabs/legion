#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestLossResolutionUsesAdmittedAuthority|TestUnknownListUsesPresentNamedAuthority|TestLateCutCompletionLeavesCurrentAuthorityAlone|TestALostContactAndAFirstListReachTheOldPathByThePersonAlone|TestOnlyAPositivelyStoredLegacyPathIsExcludedFromAProjectCut|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALateAnswerIsNotJudgedByRightsFromBefore|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut)$' ./internal/login/people ./internal/cipher/sessionpath ./cmd/cipherd
joined=$?
printf 'F3_JOINED_GREEN_EXIT %d\n' "$joined"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestDelayedAnswerKeepsAReconnectionAfterTheFind|TestAnUncertainDelayedConnectionKeepsItsRowOpenUntilAPromptAnswer)$' ./internal/cipher/closer
age=$?
printf 'F3_AGE_RED_EXIT %d\n' "$age"
[ "$joined" = 0 ] && [ "$age" = 0 ]
