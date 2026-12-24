#!/usr/bin/env bash
T=/legion/scratch/tmp/infra9586-tester
export SRC=$T/fullclone
R=$T/row.sh
M=$T/mutants4
O=./internal/dispatch/outbox/
B=./internal/bus/
CD=./cmd/dispatch/
L='^TestALaneWindowKeepsItsOrderThroughAFailedSend$'
S='^TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches$'
TO='^TestATakeOverFromAnEarlierBuildRevertsTheUnsentNewForm$'
TB2='^TestATakeOverBetweenTwoProcessesOfThisBuildRevertsNothing$'
mrow() { local label=$1 m=$2 pkg=$3 pat=$4; shift 4; $R "r3-mut-$label" "$pkg" "$pat" -overlay="$M/$m/overlay.json" "$@" >/dev/null; echo "$(cut -d'|' -f1 $T/runs/r3-mut-$label.summary | cut -c1-40) | $(grep -o 'fails: .*' $T/runs/r3-mut-$label.summary | cut -c1-200)"; }
envrun() { env -u ENVOY_TEST_BINARIES -u DISPATCH_CURRENT_COMMIT DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=$T/dispatch-base-83ec432b "$@"; }
TB='^(TestATwoBuildRollSendsEachTopicSendUnderOneID)$'
envrun $R r3-twobuild $CD "$TB" -tags twobuild -parallel 1 -v -timeout 30m >/dev/null; cut -c1-120 $T/runs/r3-twobuild.summary
for m in m11 m14; do envrun env GOFLAGS=-overlay=$M/$m/overlay.json $R r3-mut-$m-twobuild $CD "$TB" -tags twobuild -parallel 1 -v -timeout 30m >/dev/null; echo "$(cut -c1-60 $T/runs/r3-mut-$m-twobuild.summary)"; done
mrow m01 m01 $O "$S" -timeout 600s
mrow m02 m02 $O "$S" -timeout 600s
mrow m03 m03 $O "$S" -timeout 600s
mrow m04 m04 $O "$L/^first_stored\$" -timeout 600s
mrow m05 m05 $O "$L/^past_the_max_payload\$" -timeout 600s
mrow m05b m05b $O "$L/^past_the_max_payload\$" -timeout 600s
mrow m06 m06 $O '^TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem$' -timeout 600s
mrow m07 m07 $O "$L/^role_forward\$" -timeout 600s
mrow m08 m08 $O '^(TestAnOldServerGetsNoFastBatch|TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch)$' -timeout 600s
mrow m09 m09 $O '^(TestAnOldServerGetsNoFastBatch|TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch)$' -timeout 600s
mrow m09-210 m09 $O '^TestAnOldServerGetsNoFastBatchOnThe210Image$' -tags natslive -timeout 600s
mrow m10 m10 $O '^TestAPrePublishedTodayFormIDDoesNotTakeDispatchsEvent$' -timeout 600s
mrow m12 m12 $O '^TestAFormReadBeforeTheCutoffIsKeptByTheNextPass$' -timeout 600s
mrow m13 m13 $O '^TestTwoDatabasesGiveOneEventTwoIDs$' -timeout 600s
mrow m15 m15 $O "$TO" -timeout 900s
mrow m16 m16 $O "$TB2/^the.first.dies.between.its.answer.and.its.mark\$" -timeout 900s
mrow m17 m17 $O "$TB2/^the.first.stops.cleanly\$" -timeout 900s
mrow m18 m18 $O "$TO/^a.head.takes.and.dies.before.its.revert\$" -timeout 900s
mrow m19 m19 $O "$TO/^the.earlier.build.takes.a.head.s.lapsed.hold\$" -timeout 900s
mrow m20 m20 $O "$TB2/^the.second.takes.and.dies\$" -timeout 900s
mrow m21 m21 $O "$TB2/^a.head.that.took.from.the.base.dies.with.its.first.send.stored.and.unmarked\$" -timeout 900s
mrow m22 m22 $O '^TestAnAgreementLeavesAStandingCutoffWhereItIs$' -timeout 900s
mrow m23 m23 $O '^TestARowSentWhileAnEarlierBuildsLapsedRowStandsIsStoredOnce$' -timeout 900s
mrow m25 m25 $O "$L/^lost_answer\$" -timeout 600s
mrow m26 m26 $O '^TestARowAnEarlierBuildSentGoesAloneAfterTheTakeOver$' -timeout 900s
mrow b5b b5b $O '^TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives$' -timeout 900s
mrow m24 m24 $CD '^(TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished|TestOnlyTheOutboxsConnectionTakesDispatchsInbox)$' -v -timeout 900s
for m in m27h m27 m27b m27c; do mrow $m $m $CD '^(TestTheOutboxSendsNothingWhileItsInboxIsRefused|TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady)$' -v -timeout 600s; done
mrow m28 m28 $CD '^TestALostOutboxConnectionLeavesDispatchReady$' -v -timeout 600s
export CGO_ENABLED=1
mrow s1 s1 $B '^(TestAnUpdateOfTheStreamKeepsAllowBatched|TestTheKeeperKeepsAllowBatched|TestTheSwitchOfRetentionKeepsAllowBatched|TestAStreamOfTheGenerationBeforeKeepsAllowBatched)$' -race -parallel 2 -timeout 600s
mrow s2 s2 $B '^(TestTheListenerSetsNoAllowBatchedOfItsOwn)$' -race -timeout 600s
mrow s3 s3 $B '^(TestAServerVersionBelow214LeavesTheStreamAsTheListenerFindsIt)$' -race -timeout 600s
unset CGO_ENABLED
mrow s3-210 s3 ./internal/bus/legacycap/ '^(TestTheListenerServesTheStreamOnA210ServerAsAtTheBase)$' -tags natslive -timeout 600s
echo R3 MUT DONE
