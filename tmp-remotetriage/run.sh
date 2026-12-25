#!/usr/bin/env bash
# RemoteTriage's remote job: timings of the split scan tests, then single-row repros with their dumps.
cd packages/envoy || exit 1
go test -tags natslive -c -o /tmp/scan.test ./internal/fanout/scan/ || exit 1
cd internal/fanout/scan || exit 1

echo "== TIMINGS"
/tmp/scan.test -test.count=1 -test.parallel=4 -test.timeout=1500s -test.v -test.run '^(TestTheOwnerCheckReadsEachContextsAuthority|TestTheEndsFrontierSurvivesARestartAndATakeover|TestAnUndecodableKeyAppliesNothing|TestTheGateOpeningReadsTheEndsAgain|TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey|TestAPendingViewSurvivesARestart|TestAnUnreadableIdentityHoldsTheReconcile|TestRetireDecidesAWriteBacksPendingViewAtOnce|TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge|TestATakeoverDuringAMoveBackFencesTheDeposedWrite|TestAFailedMarksOnReadHoldsOnlyMarkActs|TestAFailedOwedReadTakesTheLastAnsweredRead|TestTheRepairReportSumsEachPartitionsCounts|TestAPlainRestartGatesNothingFor(AnEndOfTheOldProcesssHeldCreate|AReplayBeforeTheReconcileReachesItsSession|ACopyOfThisActivationsTerm|AListedSessionHeldBeforeItsRead)|TestAPlainRestartGatesNothingWithTheViewsHandOffHeld|TestEachWakeKeyCreateStoresTheRestoreWake)' 2>&1 |
	grep -E '^(--- |    --- |ok|FAIL|PASS|panic)|_test\.go:[0-9]+:|gave up'

repro() {
	echo "== REPRO $1 x$2"
	/tmp/scan.test -test.count="$2" -test.parallel=1 -test.timeout=600s -test.v -test.run "$1" 2>&1 | grep -v -E '^20[0-9]{2}/[0-9]{2}/[0-9]{2} .*(INFO|DEBUG) '
}
repro '^TestAWrittenBackCreateEndedByItsOwnersEnd$/^a_retried_create' 3
repro '^TestAFullBucketHoldsOnlyThePartitionsMarkWork$/^the_fence_put_refused$' 2
repro "^TestNoGateOnANeverOnStack\$/^a_repair_rehearsed" 2
echo "== DONE"
