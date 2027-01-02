set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
run() { local name=$1; shift; "$@" > "/tmp/$name.out" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; [[ $code == 0 ]] || { rc=1; tail -40 "/tmp/$name.out" | cut -c1-300; }; }
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
show() { grep -vE 'INFO|storetest:|cloned from' "$1" | grep -E '_test.go:|^ *(---|ok|FAIL|PASS)|^#|\.go:[0-9]+' | cut -c1-320 | head -${2:-20}; }
run vet-tagged go vet -tags 'testhooks multiprocess' $D/... ./cmd/dispatch
run vet-untagged go vet $D/... ./cmd/dispatch
run timed-rows-build go test -c -tags testhooks -o /tmp/docs.test $D/docs
M='^(TestTwoMigrateRunsAtOnceRepairEachParentOnce|TestMigrateReopensAParentWhoseRowWasHeldPastTheLimitOfTheStep|TestMigrateRecordsNoParentStatusReceiptWhenAReopenFails)$'
for n in 1 2 3; do go test -count=1 -tags testhooks -timeout 15m -run "$M" ./cmd/dispatch > /tmp/m.out 2>&1; echo "--- migrate $n exit $?"; show /tmp/m.out 6; done
O='^(TestAWriteOfAFreeLockWaitsForOneTryOfAStepAtMost|TestEachTurnGoesInAnyOrderOfWritesAndSteps|TestTheNextClaimOfATurnInLineWakesTheOneBehindWhoItHoldsUp)$'
go test -count=1 -v -tags testhooks -timeout 15m -run "$O" $S > /tmp/o.out 2>&1; echo "=== order exit $? (must be 0)"; show /tmp/o.out
control() { # name file sed
	sed -i "$3" $S/$2; git diff --quiet && echo "NO CHANGE $1"; go test -count=1 -tags testhooks -timeout 15m -run "$O" $S > /tmp/c.out 2>&1; echo "=== control $1 exit $? (must be 1)"; show /tmp/c.out 8; git checkout -qf .; }
control old-hold-rule turn_order_test.go 's/(turn.step || !other.step) \&\& other.number/!other.step \&\& other.number/'
control no-wake-at-a-claim turn_queue.go 's/^\tif wanted \&\& !t.waiting() {$/\tif false {/'
C='^(TestAWriteWhoseCancelIsLostHoldsNoLockOnceItsConnectionCloses|TestEachCodeKeepsItsRenderedBytes)$'
lost() { for n in 1 2 3; do go test -count=1 -tags testhooks -timeout 15m -run "$C" $S $D/docs > /tmp/l.out 2>&1; echo "--- lost cancel on $1, $n, exit $?"; show /tmp/l.out 6; done; }
lost change; head=$(git rev-parse HEAD); git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$MAIN" && git checkout -qf "$MAIN" && lost main; git checkout -qf "$head"
part store -tags testhooks -timeout 60m $S
part refs -tags testhooks -timeout 60m $D/refs
part graphstore -tags testhooks -timeout 60m $D/graphstore
echo "=== all groups ran $(date +%T), rc $rc"; exit $rc
