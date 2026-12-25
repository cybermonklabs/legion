#!/usr/bin/env bash
# Every c-order mutant, the reply path's new mutants and c-burst's window-1 control, each against its
# named case at the head in $T/fullclone, as Go -overlay copies from $T/mutants6. A mutant passes as a
# control when its case fails (exit 1, a named failure), not when the build fails.
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester
export SRC=$T/fullclone
R=$T/row.sh
M=$T/mutants6
H=$(git -C $SRC rev-parse HEAD); P=r4m-${H:0:8}
O=./internal/dispatch/outbox/
B=./internal/bus/
CD=./cmd/dispatch/
L='^TestALaneWindowKeepsItsOrderThroughAFailedSend$'
S='^TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches$'
TO='^TestATakeOverFromAnEarlierBuildRevertsTheUnsentNewForm$'
TB2='^TestATakeOverBetweenTwoProcessesOfThisBuildRevertsNothing$'
REFUSED='^(TestTheOutboxSendsNothingWhileItsInboxIsRefused|TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady)$'
mrow() { local label=$1 dir=$2 pkg=$3 pat=$4; shift 4
  if [ ! -f "$dir/overlay.json" ]; then echo "$label: NO OVERLAY"; return; fi
  $R "$P-$label" "$pkg" "$pat" -overlay="$dir/overlay.json" "$@" >/dev/null
  local s=$T/runs/$P-$label
  local build=""; grep -q 'build failed\|\[setup failed\]\|cannot use\|undefined:' "$s.stderr" "$s.json" 2>/dev/null && build=" BUILD-FAILED"
  echo "$label$build | $(grep -o 'exit=[0-9]*' $s.summary) | $(grep -o 'fails: .*' $s.summary | cut -c1-220)"
  jq -r 'select(.Action=="output") | .Output' "$s.json" 2>/dev/null | grep -E '_test.go:[0-9]+:' | head -2 | sed 's/^ */    /' | cut -c1-300
}
r3=$M/r3
mrow m01 $M/m01 $O "$S" -timeout 600s
mrow m02 $r3/m02 $O "$S" -timeout 600s
mrow m03 $M/m03 $O "$S" -timeout 600s
mrow m04 $r3/m04 $O "$L/^first_stored\$" -timeout 600s
mrow m05 $r3/m05 $O "$L/^past_the_max_payload\$" -timeout 600s
mrow m05b $r3/m05b $O "$L/^past_the_max_payload\$" -timeout 600s
mrow m06 $r3/m06 $O '^TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem$' -timeout 600s
mrow m07 $M/m07 $O "$L/^role_forward\$" -timeout 600s
mrow m08 $r3/m08 $O '^(TestAnOldServerGetsNoFastBatch|TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch)$' -timeout 600s
mrow m09 $r3/m09 $O '^(TestAnOldServerGetsNoFastBatch|TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch)$' -timeout 600s
mrow m10 $r3/m10 $O '^TestAPrePublishedTodayFormIDDoesNotTakeDispatchsEvent$' -timeout 600s
mrow m12 $r3/m12 $O '^TestAFormReadBeforeTheCutoffIsKeptByTheNextPass$' -timeout 600s
mrow m13 $r3/m13 $O '^TestTwoDatabasesGiveOneEventTwoIDs$' -timeout 600s
mrow m15 $r3/m15 $O "$TO" -timeout 900s
mrow m16 $r3/m16 $O "$TB2/^the.first.dies.between.its.answer.and.its.mark\$" -timeout 900s
mrow m17 $r3/m17 $O "$TB2/^the.first.stops.cleanly\$" -timeout 900s
mrow m18 $r3/m18 $O "$TO/^a.head.takes.and.dies.before.its.revert\$" -timeout 900s
mrow m19 $r3/m19 $O "$TO/^the.earlier.build.takes.a.head.s.lapsed.hold\$" -timeout 900s
mrow m20 $r3/m20 $O "$TB2/^the.second.takes.and.dies\$" -timeout 900s
mrow m21 $r3/m21 $O "$TB2/^a.head.that.took.from.the.base.dies.with.its.first.send.stored.and.unmarked\$" -timeout 900s
mrow m22 $r3/m22 $O '^TestAnAgreementLeavesAStandingCutoffWhereItIs$' -timeout 900s
mrow m23 $r3/m23 $O '^TestARowSentWhileAnEarlierBuildsLapsedRowStandsIsStoredOnce$' -timeout 900s
mrow m25 $r3/m25 $O "$L/^lost_answer\$" -timeout 600s
mrow m26 $r3/m26 $O '^TestARowAnEarlierBuildSentGoesAloneAfterTheTakeOver$' -timeout 900s
mrow m33 $M/m33 $O '^TestASinglePublishTimingOutAfterTheStopIsReleasedNotBackedOff$' -timeout 600s
mrow cburst-w1 $r3/cburst-w1 $O '^TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond$' -parallel 1 -timeout 900s
mrow m24 $M/m24 $CD '^TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished$' -v -timeout 900s
for m in m27 m27b m27c m27h; do mrow $m $M/$m $CD "$REFUSED" -v -timeout 600s; done
mrow m28 $M/m28 $CD '^TestALostOutboxConnectionLeavesDispatchReady$' -v -timeout 600s
mrow m29 $M/m29 $CD '^TestADispatchStartedWhileNATSIsDownServesAndItsOutboxSendsOnceConfirmed$' -v -timeout 600s
mrow m30 $M/m30 $CD '^TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain$' -v -timeout 600s
mrow m32 $M/m32 $CD '^(TestALostOutboxConnectionLeavesDispatchReady|TestTheProbesFollowTheReplyPathsSettledOutcome)$' -v -timeout 600s
mrow m34-cd $M/m34 $CD '^TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain$' -v -timeout 600s
mrow mflushcb-cd $M/mflushcb $CD '^TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady$' -v -timeout 600s
export CGO_ENABLED=1
mrow m30-bus $M/m30 $B '^TestTheFenceIsAskedBeforeEverySend$' -race -timeout 600s
mrow m31 $M/m31 $B '^TestTheReplyPathStateTable$' -race -timeout 600s
mrow m34 $M/m34 $B '^TestARegrantInTheSameLifeReconnectsBeforeTheFenceOpens$' -race -timeout 600s
mrow m35 $M/m35 $B '^TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife$' -race -timeout 600s
mrow mflushcb $M/mflushcb $B '^TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing$' -race -timeout 600s
mrow mflusherr $M/mflusherr $B '^TestTheReplyPathStateTable$' -race -timeout 600s
mrow mobsdial $M/mobsdial $B '^(TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement)$' -race -timeout 600s
mrow mobsbegan $M/mobsbegan $B '^(TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement)$' -race -timeout 600s
mrow mredial $M/mredial $B '^TestARedialedConnectionUnderARefusingGrantReadsRefused$' -race -timeout 600s
mrow mb5b $M/mb5b $B '^TestAStoppedBatchKeepsTheAnswersReadBeforeTheStop$' -race -timeout 600s
echo MUT2 DONE
