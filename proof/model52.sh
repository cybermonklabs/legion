set -u
echo "=== head $(git rev-parse HEAD) $(date +%T)"; cd packages/envoy; S=./internal/dispatch/store; cp $S/turn_order_test.go /tmp/before_test.go; echo "$PROBE" | base64 -d | gzip -d > /tmp/after_test.go
M='^(TestEachTurnGoesInAnyOrderOfWritesAndSteps|TestAWriteOfAFreeLockWaitsForOneTryOfAStepAtMost)$'
go vet -tags testhooks $S > /tmp/vet.out 2>&1; echo "=== vet exit $?"
run() { # name
	go test -count=1 -tags testhooks -timeout 20m -run "$M" $S > /tmp/$1.out 2>&1; echo "=== $1 exit $? $(date +%T)"; grep -E -A1 '^ *(---|ok|FAIL)|want|nobody|_test.go' /tmp/$1.out | cut -c1-330 | head -${2:-8}
}
# the whole play of the failing seed
run before 400 > /tmp/before.txt; head -4 /tmp/before.txt; grep -vE '^ok|^FAIL' /tmp/before.out | grep -nE 'tick (0|[1-9]|[1-9][0-9]|1[0-5][0-9]):' | grep -vE 'gives its locks back' | cut -c1-140 | head -80
cp /tmp/after_test.go $S/turn_order_test.go; git diff --stat | cat; run after
sed -i 's/for seed := range uint64(150) {/for seed := range uint64(20000) {/' $S/turn_order_test.go; run after-20000-seeds
cp $S/background.go /tmp/background.go
sed -i 's/ || t.number < ended.number || *$/ ||/' $S/background.go; git diff --stat -- $S/background.go | cat; run control-any-step-moves-another; cp /tmp/background.go $S/background.go
sed -i 's/^\t\tmaps.Copy(shared, t.known)$//' $S/background.go; git diff --stat -- $S/background.go | cat; run control-no-chain; cp /tmp/background.go $S/background.go
echo "=== all groups ran $(date +%T)"
