# Runs each fault's own test in the switchable binary: first with no fault, then with it.
T=/legion/scratch/tmp/tmp.t918FURwa1
E=/legion/scratch/tmp/ws-kept-lookup/packages/envoy
export GOMAXPROCS=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
one() { # binary dir fault test
  cd "$E/$2" || return
  env FAULT= "$T/$1-faults.test" -test.run "^($4)\$" -test.timeout 60s > "$T/out.good" 2>&1; good=$?
  env FAULT="$3" "$T/$1-faults.test" -test.run "^($4)\$" -test.timeout 60s > "$T/out.$3" 2>&1; bad=$?
  echo "== $3 ($4): without the fault exit $good, with it exit $bad"
  grep -aE "_test\.go:[0-9]+:" "$T/out.$3" | grep -av "listener log" | head -2 | cut -c1-330
}
B="bus internal/bus"; L="listener cmd/listener"; D="outbox internal/dispatch/outbox"
case "$1" in
bus)
one $B step-by-subject TestNoSearchForALanesNextKeptMessageCrossesAnotherKeptMessage
one $B count-not-used TestALanesOnlyMessageCostsNoWalk
one $B count-behind-used TestAFormerLeadersCountOfOneSkipsNoCopy
one $B witness-not-checked TestAStreamThatLosesItsTailUnderASearchHidesNoCopy
one $B place-not-checked TestAStreamThatLosesItsTailUnderASearchHidesNoCopy
one $B jump-not-checked TestAStreamThatLosesItsTailUnderASearchHidesNoCopy
one $B end-off-by-one TestTheNextKeptMessageIsTheOneASearchBySubjectAnswers
one $B newest-not-read-again TestALaneThatLeavesDuringTheWalkEndsIt
one $B walk-progress-lost TestAWalkThatEndsEarlySaysWhereALaterOneGoesOn
one $B unreadable-is-end TestAWalkTheLeaderCannotServeIsNotTheEndOfTheLane
one $B new-inbox-each-try TestAStoredReadTakesTheFirstAnswerToAnyOfItsRequests
one $B sent-twice TestAStoredReadMadeDuringAnOutageIsSentOnceAfterTheReconnect
one $B search-again-after-1s TestASearchIsNotSentAgainInTheSecondsItCanTake
one $B failed-resend-drops-answer TestAResendThatFailsLeavesTheAnswerToAnEarlierRequest
one $B no-responders-swallowed TestAResendThatFailsLeavesTheAnswerToAnEarlierRequest
;;
listener)
one $L search-by-lane TestAHandoverFindsARolesFarNextCopyWithNoSearchOfItsLane
one $L seen-copy-by-name TestASweptHandoverReadsItsLaneFromTheFirstCopyTheWalkFoundPastItsCursor
one $L no-sweep-walk TestADrainGoesOnFromTheSweepsLastWalk
one $L no-sweep-walk TestAClaimReadsTheCopiesTheSweepSawWaitWithNoWalk
one $L walk-end-not-checked TestADrainGoesOnFromTheSweepsLastWalk
one $L empty-walk-left TestASweepAnsweredByAFormerLeaderHidesNoCopy
one $L sweep-end-not-checked TestASweepWhoseStreamLosesItsTailUnderItHidesNoCopy
one $L pass-progress-lost TestADrainWhoseWalkFailedGoesOnFromWhereItStopped
one $L end-from-cursor TestAnEndWriteWhoseAnswerIsLostIsFoundWithNoSearchFromTheOldCursor
one $L unread-is-404 TestARepeatOfAKeptMessageThatCannotBeReadBackIsNotAnsweredAsNoHolder
one $L unconfirmed-miss-is-404 TestAnUnkeptPublishIsRefusedAsUnclaimedOnlyOnALeadersWord
one $L live-holder-is-404 TestAnUnkeptPublishIsRefusedAsUnclaimedOnlyOnALeadersWord
one $L hidden-holder-told TestAnUnkeptPublishTellsNothingOfAHolderItsSenderMayNotSee
one $L mark-checked-first TestASweepWhoseStreamLosesItsTailAtItsStartHidesNoCopy
one $L seen-copy-end-not-checked TestAClaimWhoseCursorTheStreamLostTakesEachCopyTheLaneHolds
one $L walk-end-not-reread TestASweepWhoseStreamLosesItsTailAfterItsWalkHidesNoCopy
one $L last-cursor-only TestASweepWhoseStreamLosesACursorItReadHidesNoCopy
one $L end-below-mark TestASweepAnsweredByAFormerLeaderHidesNoCopy
one $L walk-skipped-below-mark TestASweepAnsweredByAFormerLeaderHidesNoCopy
;;
outbox)
one $D outbox-search-by-lane TestAHandoverWalksAFarLaneInSlices
one $D one-slice TestAHandoverWalksAFarLaneInSlices
one $D found-slice-again TestAHandoverWalksAFarLaneInSlices
one $D handover-progress-lost TestAHandoverWalksAFarLaneInSlices
one $D holder-not-read-again TestAHandoverWalksAFarLaneInSlices
one $D handover-unbounded TestAHandoverStillWalkingAtItsBoundIsLeftToTheSweep
one $D expiry-progress-lost TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped
;;
esac
