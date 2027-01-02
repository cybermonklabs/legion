# Runs inside the Job: the slow docs test and the tests of the room closes at the repair, with the race detector, and the slow test at main beside it.
set -u
M=ea013dd97fa45b46fcac7b610d68de8ce00c802c; top=$(git rev-parse --show-toplevel); P=./internal/dispatch/docs
S='^TestAnIssueCloseIsRereadWhileMoreRemovalsThanTheLeastQueueWaitForOneLock$'
build() { cd "$top/packages/envoy" && go test -c -race -tags testhooks -o "/tmp/$1.test" $P || exit 1; echo "=== built $1 at $(git rev-parse HEAD) $(date +%T)"; }
run() { (cd "$top/packages/envoy/internal/dispatch/docs" && "/tmp/$1.test" -test.count="$3" -test.v -test.timeout 20m -test.run "$2") > /tmp/out 2>&1; echo "=== $1 $4 exit $? $(date +%T)"; grep -E "$5" /tmp/out | cut -c1-240; }
C=$(git rev-parse HEAD); build repair; run repair "$S" 3 slow '^--- |_test.go:|panic|DATA RACE'
run repair 'Settle|Deleted|Removal|Room.*Lock|Lock.*Room|Reread|DeleteCheck|RetryingRoom' 1 neighbours '^--- FAIL|^ok|^FAIL|^PASS|_test.go:[0-9]+:|panic|DATA RACE'
echo "passed: $(grep -cE '^--- PASS' /tmp/out)"
cd "$top" && git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && build main; run main "$S" 3 slow '^--- '
