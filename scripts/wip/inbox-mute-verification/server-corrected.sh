#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" refs/jj/keep/d7b7afed0da74a83c3773b06f20e895e04eef3cb
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == d7b7afed0da74a83c3773b06f20e895e04eef3cb && $(git rev-parse HEAD^{tree}) == c468906df74f7da9e25a0fc7f23549177232b20a ]]
[[ $(git rev-parse HEAD^1^1) == 44ea7cb001b3b049ccb75626481ae47afd528025 && $(git rev-parse HEAD^1^2) == 7723b7bb9940fb53160baed42a8158879c122b7c ]]
printf 'PRIVATE_SOURCE head=%s tree=%s first_parent=%s main=%s\n' d7b7afed0da74a83c3773b06f20e895e04eef3cb c468906df74f7da9e25a0fc7f23549177232b20a 44ea7cb001b3b049ccb75626481ae47afd528025 7723b7bb9940fb53160baed42a8158879c122b7c
[[ -z $(git status --porcelain) ]]
out=/work/thread-mute-server
mkdir -p "$out"
db=(env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_MIGRATION_BASE=7723b7bb9940fb53160baed42a8158879c122b7c DISPATCH_MIGRATION_HEAD=d7b7afed0da74a83c3773b06f20e895e04eef3cb)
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
migrations=(TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema TestTheApplyOrderTestFindsADivergentPair TestTheApplyOrderTestPassesACommutingPair TestTheAddedAndMergedMigrationsAgreeInBothOrders TestIssueMessageRootRepairKeepsLegacyMarksAndSerializesWithTheirWriters TestIssueMessageTriggerUpgradeRefusesAnOpenLegacyInsert TestUserThreadsSeedStopsTheMessageWalkWhereTheTriggerDoes TestTheVersionFormMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites TestEveryDownFileRestoresTheSchemaBeforeItsUp)
pattern=$(IFS='|'; printf '^(%s)$' "${migrations[*]}")
"${db[@]}" go -C packages/envoy test ./internal/dispatch/store -count=1 -timeout=12m -v -run "$pattern" | tee "$out/upgrade.log" || status=1
for test in "${migrations[@]}"; do grep -Fq -- "--- PASS: $test " "$out/upgrade.log" || { echo "FAILED or UNKNOWN: $test"; status=1; }; done
if grep -E -- '--- (FAIL|SKIP):' "$out/upgrade.log"; then status=1; fi
printf 'RESULT tests=%d migrations=%d status=%d\n' "${#targets[@]}" "${#migrations[@]}" "$status"
set -euo pipefail
work=$(mktemp -d "${TMPDIR:?}/mute-lanes.XXXXXXXX")
file="$PWD/packages/envoy/internal/dispatch/api/route_callers_parts_test.go"
cp "$file" "$work/lanes.go"
cat >> "$work/lanes.go" <<'EOF'

func TestListMuteLanes(t *testing.T) {
    for _, held := range dealtCallerParts(callerMounts(t)) {
        for _, m := range held.mounts {
            switch m.name() {
            case "GET /api/v2/me/inbox/dismissed", "GET /api/v2/me/inbox/dismissed/{kind}/{id}", "POST /api/v2/me/inbox/mute", "PATCH /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/marks", "GET /api/v2/me/threads", "POST /api/v1/me/inbox/dismiss", "GET /api/v1/me/replies":
                t.Logf("MUTE_LANE %s %s", held.part.name(), m.name())
            }
        }
    }
}
EOF
printf '{"Replace":{"%s":"%s"}}\n' "$file" "$work/lanes.go" > "$work/overlay.json"
"${db[@]}" go -C packages/envoy test -overlay="$work/overlay.json" -count=1 -run '^TestListMuteLanes$' -v ./internal/dispatch/api | tee "$out/lanes.log"
[[ $(grep -c 'MUTE_LANE Test' "$out/lanes.log") == 18 ]]
mapfile -t targets < <(awk '/MUTE_LANE Test/{for (i=1; i<NF; i++) if ($i=="MUTE_LANE") print $(i+1)}' "$out/lanes.log" | sort -u)
[[ ${#targets[@]} -gt 0 ]]
pattern=$(IFS='|'; printf '^(%s)$' "${targets[*]}")
printf 'Unmodified source, selected caller parts %s\n' "$pattern"
git diff --exit-code
"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -run "$pattern" -count=1 -timeout=16m -parallel=4 -v | tee "$out/parts.log" || status=1
for test in "${targets[@]}"; do grep -Fq -- "--- PASS: $test " "$out/parts.log" || { echo "FAILED or UNKNOWN: $test"; status=1; }; done
check_route_receipts() {
  local lines=$1 part method path
  while read -r part method path; do
    grep -Fq -- "--- PASS: $part/${method}_$path (" <<< "$lines" || return 1
  done < <(sed -nE 's/^.*MUTE_LANE (Test[^ ]+) ([^ ]+) ([^ ]+)$/\1 \2 \3/p' "$out/lanes.log")
}
parts=$(<"$out/parts.log")
control=$(sed '/--- PASS: Test[^ /]*OnPublicWrites[0-9]*\/POST_\/api\/v2\/me\/inbox\/mute (/d' "$out/parts.log")
if [[ "$control" == "$parts" ]] || check_route_receipts "$control"; then
  echo 'Route receipt omission control did not fail'; status=1
else
  echo 'Route receipt omission control failed as expected'
fi
if check_route_receipts "$parts"; then
  echo 'MUTE_ROUTE_RECEIPTS pairs=18'
else
  echo 'MUTE_ROUTE_RECEIPTS missing a selected route/project verdict'; status=1
fi
if grep -E -- '--- (FAIL|SKIP):' "$out/parts.log"; then status=1; fi
"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -count=1 -timeout=10m -v -run '^TestV2RouteTour$/^(contract|unknown-keys|undeclared-members|missing-objects|unauthenticated|replays|conditional-reads)$/^(GET_|POST_|PATCH_)$/^api$/^v2$/^me$/^(inbox|marks|threads.*)$' | tee "$out/tour.log" || status=1
for route in GET_/api/v2/me/inbox/dismissed 'GET_/api/v2/me/inbox/dismissed/{kind}/{id}' POST_/api/v2/me/inbox/mute; do
  grep -Fq "PASS: TestV2RouteTour/contract/$route (" "$out/tour.log" || { echo "FAILED or UNKNOWN: tour $route"; status=1; }
done
printf 'INBOX_CALLERS parts=%d status=%d\n' "${#targets[@]}" "$status"

"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -count=1 -timeout=10m -v -run '^(TestEveryGoingWriteIsBoundOrExcluded|TestEveryRouteDeclaresWhoMayCallIt)$' | tee "$out/composed.log" || status=1
for test in TestEveryGoingWriteIsBoundOrExcluded TestEveryRouteDeclaresWhoMayCallIt; do
  grep -Fq -- "--- PASS: $test " "$out/composed.log" || status=1
done
go -C packages/envoy vet ./internal/dispatch/api || status=1
(cd packages/envoy && bash scripts/code-rules-vet.sh) || status=1
printf 'INTEGRATION_SERVER status=%d\n' "$status"
exit "$status"
