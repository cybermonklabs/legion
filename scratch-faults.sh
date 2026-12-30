#!/bin/bash
# Runs the fan-out harness's tests, then each fault against its own test. Run from the repository's root.
cd packages/envoy || exit 1
go test -race -count=1 -tags natslive -timeout 20m ./internal/fanout/fanouttest/ ./internal/fanout/state/ ./internal/fanout/logread/ ./internal/fanout/copywrite/ ./internal/fanout/unanswered/ 2>&1 | grep -v 'INFO envoy nats' | cut -c1-500 | tail -60; bad=${PIPESTATUS[0]}
go test -count=1 -skip '^TestPace$' ./internal/fanout/fanouttest/pace/ ./internal/fanout/fanouttest/cmd/pace/ 2>&1 | tail -20; bad=$((bad + PIPESTATUS[0]))
cd ../..
while read -r package patch test; do
  p=packages/envoy/internal/fanout/$package/faults/$patch.patch
  git apply "$p" || { echo "FAULT $package/$patch does not apply"; bad=1; continue; }
  out=$(cd packages/envoy && go test -count=1 -tags natslive -timeout 10m -run "$test" ./internal/fanout/$package/ 2>&1); code=$?
  grep -q -- '--- FAIL' <<<"$out" || { echo "FAULT $package/$patch WAS NOT CAUGHT"; bad=1; }
  echo "FAULT $package/$patch: exit $code"; grep -E '^ *--- FAIL|_test.go:[0-9]+:' <<<"$out" | grep -v 'stores are in memory' | cut -c1-260 | head -4
  git apply -R "$p"
done <<'LIST'
fanouttest day-before-the-lists-are-taken TestTheDayKeepsItsOrderInALogThatTakesTheListsLate
fanouttest gap-result-as-copy TestCoveredCopyMakesAStandingGapRow
fanouttest marked-session-loses-a-copy TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies
fanouttest renewal-first-number TestRenewedListRowKeepsOwnFirstWritingAndWriter
fanouttest renewal-writer-id TestRenewedListRowKeepsOwnFirstWritingAndWriter
fanouttest server-without-sync TestRigGivesEachMemberTheHubsSync
fanouttest server-without-wait TestTheProbeTakesOnly|TestRigRefusesServersWhoseLeadersDoNotWait
fanouttest slice-waits-for-one-session TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies
fanouttest missing-answer-counts TestAWriteIsSentAgainForAsLongAsNoServerAnswers
fanouttest mark-under-the-old-claim TestALateWriteCannotUndoANewerOne
fanouttest claim-not-looked-at TestAnOldOwnerWritesNoRowOverTheNewOwners
logread request-without-limit TestLiveNextGoesOnWhereNobodyAnswersARequest
logread deletion-waited-for TestLiveNextGoesOnWhereNobodyAnswersARequest
logread uncapped-pull TestLiveEightReadersBoundOutstandingBytes
state request-without-limit TestARequestWithoutAnAnswerEndsAtTheClientsLimit
state began-from-current-place TestLaterPlaceKeepsTheFirstBegan
state began-reset-after-unknown TestAPlaceWithoutAReadableBeganStartsAtNumberZero
copywrite copy-with-message-id TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay
copywrite same-source-from-earlier-stay TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay
copywrite one-copy-in-flight TestSessionOrderAndOtherSessionsPass
LIST
echo "exit $bad"; exit $bad
