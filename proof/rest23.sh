# Runs inside the Job: store, refs and graphcensus whole, the api tests that failed before main's repairs, and the api packages that the steps reach.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"
cd packages/envoy; D=./internal/dispatch; T=$D/api/tests
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
part lift -tags testhooks -timeout 10m -run '^(TestAStep.*|TestTheLast.*|TestABackground.*)$' $D/store
part failed-before -tags testhooks -timeout 20m -run '^(TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart1|TestAFrameHidesTheActAndOriginOfABrokerTokensWriter|TestARepeatedIssueWriteNamesNoHiddenBlockerThatAFreshReadLeavesOut|TestTheKeyFillLeavesTheRestOfTheTimeAfterEachBatch|TestTheKeyFillWaitsForTheWriteAheadLogItsBatchWrote)$' $T/access $T/legion $T/routes $T/search
part cmd -timeout 40m -tags 'testhooks multiprocess' -run '^(TestTheServerAnswersOnlyAfterTheParentStatusRepair|TestAStopDuringParentStatusRepairExitsCleanly|TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled)$' ./cmd/dispatch
for p in $D/store $D/refs $D/graphcensus $T/issuestate $T/documents $T/conversations; do part "$(basename $p)" -tags testhooks -timeout 60m $p; done
exit $rc
