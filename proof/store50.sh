set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
show() { grep -vE 'INFO|storetest:' "$1" | grep -E '_test.go:|^ *(---|ok|FAIL|PASS)|^#|\.go:[0-9]+|RESULT' | cut -c1-320 | head -${2:-60}; }
go vet -tags testhooks $S $D/refs $D/docs $D/api/... > /tmp/vet.out 2>&1; echo "=== vet exit $? $(date +%T)"; tail -20 /tmp/vet.out | cut -c1-300
NEW='^(TestTheWritesThatWaitWhenAStepEndsGoBeforeTheStepsBehindIt|TestNoWriteOfAnotherProcessWaitsForTwoLaterBatchesOfAnItem|TestAStepGoesOnceItFoundTheLockOfAnotherProcessFreeTwoTimesInARow)$'
go test -count=1 -tags testhooks -timeout 10m -run "$NEW" $S > /tmp/new.out 2>&1; echo "=== new exit $? (must be 0) $(date +%T)"; show /tmp/new.out
control() { # name file sed-expression
	sed -i "$3" $S/$2; git diff --stat | cat; go test -count=1 -tags testhooks -timeout 10m -run "$NEW" $S > "/tmp/$1.out" 2>&1; echo "=== control $1 exit $? (must be 1) $(date +%T)"; show "/tmp/$1.out"; git checkout -qf .
}
control steps-stay background.go '/^func (q \*turnQueue) placeStepsAnew/a return'
control no-number-at-grant turn_queue.go 's/^\tif t.number == stepWithoutNumber {$/\tif false {/'
control once-for-the-pass background.go 's/if p.last.Swap(batch) == batch .*{$/if p.last.Swap(batch); false {/'
control one-free-try turn.go 's/if w.step != nil \&\& w.step.again != (turnLock{}) \&\& w.queue.hasNoNumber(w.turn) {/if false {/'
echo "$PROBE" | base64 -d | gzip -d > $S/order_probe_test.go
probe() { go test -count=1 -v -tags testhooks -timeout 30m -run TestProbeHowManyWaitingWritesGoAfterTheNextBatch $S > /tmp/probe.out 2>&1; echo "=== probe $1 exit $? $(date +%T)"; show /tmp/probe.out; }
probe two-free-tries
sed -i 's/if w.step != nil \&\& w.step.again != (turnLock{}) \&\& w.queue.hasNoNumber(w.turn) {/if false {/' $S/turn.go; probe one-free-try; git checkout -qf .; rm $S/order_probe_test.go
go test -c -tags testhooks -o /tmp/store.test $S; (cd $S && for n in 1 2 3 4 5 6; do /tmp/store.test -test.count=40 -test.run "$NEW" > /tmp/many$n.out 2>&1 & done; wait); echo "=== the new tests 240 times, 6 at once $(date +%T)"; grep -hcE '^ok|^PASS' /tmp/many*.out | paste -sd' '; grep -hE '_test.go:|^--- FAIL' /tmp/many*.out | grep -v storetest: | cut -c1-250 | head -20
for p in store refs docs; do go test -json -count=1 -tags testhooks -timeout 90m $D/$p > /tmp/$p.json 2>&1; echo "=== $p exit $? $(date +%T)"; python3 /tmp/filter.py /tmp/$p.json; done
echo "=== all groups ran $(date +%T)"
