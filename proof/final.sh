# Runs inside the Job: the four packages, then the named api tests in the packages that hold them.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"; grep -m1 'model name' /proc/cpuinfo
cd packages/envoy; D=./internal/dispatch; T=$D/api/tests
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 -tags testhooks "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
for p in $PACKAGES; do part $p -timeout 60m $D/$p; done
for p in $APIPKGS; do part api-$p -timeout 30m -run "^($NAMED)\$" $T/$p; done
part cmd -timeout 40m -tags 'testhooks multiprocess' -run '^(TestTheServerAnswersOnlyAfterTheParentStatusRepair|TestAStopDuringParentStatusRepairExitsCleanly|TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled|TestASurvivingWorkerTakesEveryLeaseAndHoldOfAKilledOne|TestAWorkerAloneDoesTheWorkOfEachLoop)$' ./cmd/dispatch
exit $rc
