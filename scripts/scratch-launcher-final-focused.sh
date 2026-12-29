#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
roots='TestClaudeKeeperFailedSourceSaveCannotRestoreTheOldPrefixAfterARewrite|TestClaudeKeeperReadsTranscriptBytesBeforeSavingTheirSources|TestClaudeKeeperRestoreRemembersGrowthBeforeTheLocalListIsCutBack|TestClaudeKeeperSettledEmptySourceRowCannotAdoptAnOlderWholeList|TestClaudeKeeperAdoptionRepeatsTheWordsThenSourcesRead|TestClaudeKeeperOwnedSaveMarksAWholeLineCutBeforeAdvancing|TestKeeperSourceWalkRedeclaresASourceLostAcrossRestart|TestKeeperSourceWalkKeepsARestoredDeclarationAcrossASameVolumeStart'
go -C packages/daemon test ./internal/launcher -vet=off -count=1 -v -timeout=3m -run "^($roots)\$"
roots='TestKeeperSourceReconciliationKeepsValidPrefixesAndSeparateLossEntries|TestKeeperSourceBoundRetainsTheKnownPrefix|TestKeeperSourceLinesDoNotChangeTheirInputAcrossFencePadding|TestKeeperTranscriptWritesAndReceiptsRequireTheConfirmedSourceLength|TestKeeperSourceRepairDropsOnlyTheInvalidTailAndKeepsItsLossEntrySeparate'
go -C packages/daemon test ./internal/ompsessions -vet=off -count=1 -v -timeout=3m -run "^($roots)\$"
go -C packages/daemon test ./internal/launcher -vet=off -count=1 -v -timeout=4m -run '^TestNoOrderOfEventsLosesASavedLine$/^a_whole_source_list_'
go -C packages/daemon test ./internal/launcher -vet=off -count=1 -v -timeout=3m -run '^(TestTheKeeperWalkSeesMissingSourceEvidence|TestTheKeeperWalkSeesALoss)$'
