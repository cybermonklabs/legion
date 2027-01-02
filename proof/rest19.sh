# Runs inside the Job: the tests that failed at C16, then the whole api tree.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"
cd packages/envoy; D=./internal/dispatch; T=$D/api/tests
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
echo "=== vet $(date +%T)"; go vet -tags testhooks $D/... 2>&1 | tail -40; [[ ${PIPESTATUS[0]} == 0 ]] && echo "vet passed $(date +%T)" || rc=1
part repaired -tags testhooks -timeout 20m -run 'TestARepairReportsFailureAfterRepairingItsOtherIssues|TestTheBootRepairReturnsOnceItsHeldTreeStoreEnded|TestTheRepairWritesWhatAReopenWrites|TestTwoStartsTogetherRepairEachIssueOnce|TestAReaderOfLaterMentionsMissesNoLink' $T/issuestate $T/documents
part cmd -timeout 40m -tags 'testhooks multiprocess' -run '^(TestTheServerAnswersOnlyAfterTheParentStatusRepair|TestAStopDuringParentStatusRepairExitsCleanly|TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled)$' ./cmd/dispatch
for p in $(go list -tags testhooks $D/api/...); do n=$(basename $p); part "api-$n" -tags testhooks -timeout 40m $p; done
exit $rc
