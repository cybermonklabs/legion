#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" refs/jj/keep/cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649 && $(git rev-parse HEAD^{tree}) == f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a ]]
[[ $(git rev-parse HEAD^1) == 806d7d46032c7eaaf5e3f8586ded923c7217d26f && $(git rev-parse HEAD^2) == d9a8040c67e03d302c1708da78c58fb7deea8205 ]]
printf 'PRIVATE_SOURCE head=%s tree=%s published=%s main=%s\n' cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649 f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a 5405ab129600a57d181b817617f355d3ae094b3e d9a8040c67e03d302c1708da78c58fb7deea8205
[[ -z $(git status --porcelain) ]]
out=/work/thread-mute-server
mkdir -p "$out"
db=(env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_MIGRATION_BASE=d9a8040c67e03d302c1708da78c58fb7deea8205 DISPATCH_MIGRATION_HEAD=cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649)
"${db[@]}" python3 "$RT_INPUTS/controls.py"
git diff --exit-code
api() {
  "${db[@]}" DISPATCH_READ_DRIVE_ROWS='GET /api/v2/me/inbox/dismissed,GET /api/v2/me/inbox/dismissed/{kind}/{id},GET /api/v2/me/threads,GET /api/v1/me/replies,GET /api/v2/comments/{id},GET /api/v1/comments/{id}' go -C packages/envoy test ./internal/dispatch/api -count=1 -timeout=12m -v -run "$1"
}
targets=(TestTheV1StreamFlushesThroughItsSuccessorLink TestV2MarksAnswerWhatEachKindStores TestRevokedThreadMarkReplayDoesNotRevealADeletedRoot TestRestoreChecksAccessAfterTheProjectLockAndBeforeReplayingAMark TestTheAccessCasesReadAsTheLedgerSays TestInboxMuteHeldReplaysAnEnabledWriteWithoutClaimingANewKey TestInboxMuteHeldRefusesCreationAndLeavesExistingMuteRestorable TestMutedAskThreadStaysRestorableWhenTheAskIsHandedToTheMuter TestMuteNeedsAVisibleReplyOrPriorDismissal TestV2InboxMuteStatusRequiresCurrentAccessAndOwnDirectRoot TestARevokedPersonCannotReadTheirMentionedThread TestAMentionInV2WritesReachesThePerson TestV2BulkMarksWriteAllOrNothing TestV2BulkMarksOfOnePersonAtOnceBothLand TestV2BulkMarksOfTwoPeopleAtOnceBothLand TestV2BulkMarksAndTheV1InboxWritesOfOnePersonAtOnceAllLand TestARequestForAPrivateProjectsAskAnswersAsAMissingOne TestMoveToInboxEndsMuteThroughEitherMarksAPI TestKeyedCommandReplayChecksProjectVisibility TestKeyedReversalChecksTheArtifactOfItsHeldSuggestion TestKeyedReversalChecksTheRelationshipsOfItsHeldRows TestKeyedReversalAgreesWithFirstReceiptVisibility TestCommandReviewAndReversalAreOwnerScopedAndReplaySafe TestAKeyedRepeatOfAnAnswerADeleteEndedGivesNoPartOfTheDeletedText TestADeleteEndsAKeptAnswerWhateverTimeItBegan TestAKeptRefusalListingAPostThatIsThenDeletedIsReplayedAsKept TestAKeptAnswerHoldingNoTextOfADeletedPostIsReplayedAsKept TestAKeyedRepeatAfterADeleteGivesThePostAsItStandsNow TestARepeatUnderAKeyReplaysTheFirstAnswerAndRunsOnce TestAKeyReusedForAnotherRequestIsRefused TestARepeatWhileTheFirstRunsIsInFlight TestAnAnswerPastTheKeptSizeReplaysItsStatusAlone TestAV2PutAndDeleteAreKeyedAndAV1OneIsNot TestMuteKeepsEachKindOfThreadOutWhileSomebodyElseWrites TestMuteRefusesFiltersRestoreMissingOrStaleDrawAndSessionScope TestNamedMuteOmitsAThreadAfterItsProjectMembershipIsRevoked TestNamedMuteRefusesProjectQueryWithoutWriting TestNamedMuteRechecksProjectGrantAfterWaitingForItsLock TestNamedAgentMarksCheckUnreadRepliesPerRoot TestMuteAndDismissFollowDeepAgentReplies TestSessionIssueReplyDoesNotLockTheRootAsAnAgentThread TestMuteAndDismissFollowDeepIssueMessages TestDismissEndsWhenSomebodyElseWritesAgain TestMuteKeepsAReplyOutAfterAnotherPersonWrites TestDismissLeavesTheUnreadCountAsItWas TestTheMarksRoutesNameHowManyThreadsTheyDismissed TestWriteRecipientsNameAPersonWhoDismissedTheThreadAndLeaveOutOneWhoMutedIt TestV2DismissedInboxRefusesWrongScopeAndPaging TestV2DismissedInboxAppliesItsDeclaredFiltersAndCursor TestV2DeclaredAuthority TestPreparedKeyedRequestRetainsCleanupUntilOwnershipTransfers TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey TestEveryRouteDeclaresWhoMayCallIt TestRegisterRefusesARouteWithNoCallerRule TestTheCallerGateRefusesEveryCallerItsRuleDoesNotAdmit TestCallerPartitionNamesWhatItsPartsMissOrRepeat TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter)
pattern=$(IFS='|'; printf '^(%s)$' "${targets[*]}")
status=0
api "$pattern" | tee "$out/clean.log" || status=1
for test in "${targets[@]}"; do grep -Fq -- "--- PASS: $test " "$out/clean.log" || { echo "FAILED or UNKNOWN: $test"; status=1; }; done
if grep -E -- '--- (FAIL|SKIP):' "$out/clean.log"; then status=1; fi
for row in 'GET_/api/v2/me/inbox/dismissed' 'GET_/api/v2/me/inbox/dismissed/{kind}/{id}' 'GET_/api/v2/me/threads' 'GET_/api/v1/me/replies' 'GET_/api/v2/comments/{id}' 'GET_/api/v1/comments/{id}'; do
  grep -F -- "/$row (" "$out/clean.log" | grep -Fq -- 'PASS: TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter/' || { echo "FAILED or UNKNOWN: $row"; status=1; }
done
if go -C packages/envoy run ./cmd/dispatch openapi --check; then echo 'OPENAPI checked'; else status=1; fi
git diff --exit-code
"${db[@]}" go -C packages/envoy test ./cmd/dispatch -run '^TestSettingsReachTheirReaders$/^(DISPATCH_INBOX_MUTE_ENABLED|DISPATCH_ISSUE_CREATE_SCOPE|DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS)$' -count=1 -v | tee "$out/settings.log" || status=1
for key in DISPATCH_INBOX_MUTE_ENABLED DISPATCH_ISSUE_CREATE_SCOPE DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS; do
  grep -Fq -- "--- PASS: TestSettingsReachTheirReaders/$key " "$out/settings.log" || status=1
done
migrations=(TestTheApplyOrderTestFindsADivergentPair TestTheApplyOrderTestPassesACommutingPair TestTheAddedAndMergedMigrationsAgreeInBothOrders TestIssueMessageRootRepairKeepsLegacyMarksAndSerializesWithTheirWriters TestIssueMessageTriggerUpgradeRefusesAnOpenLegacyInsert TestUserThreadsSeedStopsTheMessageWalkWhereTheTriggerDoes TestTheVersionFormMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites TestEveryDownFileRestoresTheSchemaBeforeItsUp)
pattern=$(IFS='|'; printf '^(%s)$' "${migrations[*]}")
"${db[@]}" go -C packages/envoy test ./internal/dispatch/store -count=1 -timeout=12m -v -run "$pattern" | tee "$out/upgrade.log" || status=1
for test in "${migrations[@]}"; do grep -Fq -- "--- PASS: $test " "$out/upgrade.log" || { echo "FAILED or UNKNOWN: $test"; status=1; }; done
if grep -E -- '--- (FAIL|SKIP):' "$out/upgrade.log"; then status=1; fi
printf 'RESULT tests=%d migrations=%d status=%d\n' "${#targets[@]}" "${#migrations[@]}" "$status"
exit "$status"
