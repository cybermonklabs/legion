set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
show() { grep -vE 'INFO|storetest:' "$1" | grep -E '_test.go:|^ *(---|ok|FAIL|PASS)|^#|\.go:[0-9]+|ms |number|went' | cut -c1-260 | head -${2:-60}; }
go vet -tags testhooks $S $D/refs > /tmp/vet.out 2>&1; echo "=== vet exit $? $(date +%T)"; tail -20 /tmp/vet.out | cut -c1-300
NEW='^(TestAWriteThatLoadsItsDocumentHoldsUpTheNextStepOfTheItemAndNoWrite|TestEachWriteThatWaitsWhenAStepEndsGoesBeforeTheNextStepOfItsPass|TestAKeptPlaceHoldsItsDocumentsAlwaysAndItsOwnerWhileNothingReadsThem)$'
go test -count=1 -tags testhooks -timeout 10m -run "$NEW" $S > /tmp/new.out 2>&1; echo "=== new exit $? (must be 0) $(date +%T)"; show /tmp/new.out
go test -count=1 -tags testhooks -timeout 20m -run '^(TestALineOf|TestEachWriterOfALine|TestAWriterPassesAnEdit|TestAnEdit|TestTheLocksOfOneList|TestWritersOf|TestAStep|TestTheStep|TestATurn|TestAWrite|TestTwo|TestEach|TestAKept|TestARepeat)' $S > /tmp/model.out 2>&1; echo "=== model exit $? (must be 0) $(date +%T)"; show /tmp/model.out 120
go test -count=1 -v -tags testhooks -timeout 10m -run '^TestProbeTheOrderOfWritesAndSteps$' $S > /tmp/probe.out 2>&1; echo "=== probe with the repair exit $? $(date +%T)"; show /tmp/probe.out 200
git show 74229a885a5ff8396a6edccf8584c5cdf4b56c81:packages/envoy/internal/dispatch/store/turn_order.go > $S/turn_order.go
go test -count=1 -tags testhooks -timeout 10m -run "$NEW" $S > /tmp/control.out 2>&1; echo "=== control, the order as before, exit $? (must be 1) $(date +%T)"; show /tmp/control.out
go test -count=1 -v -tags testhooks -timeout 10m -run '^TestProbeTheOrderOfWritesAndSteps$' $S > /tmp/probe0.out 2>&1; echo "=== probe before the repair exit $? $(date +%T)"; show /tmp/probe0.out 200
git checkout -qf .
go test -count=1 -tags testhooks -timeout 10m -run '^TestAPassNamesOnlyTheLinksWithoutANode$' $D/refs > /tmp/nameless.out 2>&1; echo "=== nameless exit $? (must be 0) $(date +%T)"; show /tmp/nameless.out
control() { # name sed-expression
	sed -i "$2" $D/refs/block_nodes.go; git diff --stat; go test -count=1 -tags testhooks -timeout 10m -run '^TestAPassNamesOnlyTheLinksWithoutANode$' $D/refs > "/tmp/$1.out" 2>&1; echo "=== control $1 exit $? (must be 1) $(date +%T)"; show "/tmp/$1.out"; git checkout -qf .
}
control every-pair 's/^\tif len(b.nameless) == 0 {$/\tif b.nameless = b.pairs; len(b.nameless) == 0 {/'
control none 's/^\t\tb.nameless = append(b.nameless, pair)$//'
go test -json -count=1 -tags testhooks -timeout 60m $S > /tmp/store.json 2>&1; echo "=== store exit $? $(date +%T)"; python3 /tmp/filter.py /tmp/store.json
echo "=== all groups ran $(date +%T)"
