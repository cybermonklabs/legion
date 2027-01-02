set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch
show() { grep -vE 'INFO|storetest:' "$1" | grep -E '_test.go:|^ *(---|ok|FAIL|PASS)|^#|\.go:[0-9]+' | cut -c1-320 | head -${2:-60}; }
go vet -tags testhooks $D/store $D/refs $D/docs > /tmp/vet.out 2>&1; echo "=== vet exit $? $(date +%T)"; tail -20 /tmp/vet.out | cut -c1-300
NEW='^(TestALastBatchOfListedBlocksAloneIsNotStoppedAtTheLimit|TestALastBatchThatAnEarlyOneCanShortenIsStoppedAndThenSplit|TestAPassTooSlowAtEachSizeHalvesUntilItEnds|TestOnlyACompleteIndexClearsTheEnds|TestThreeEndsInARowForOneDocumentRaiseTheSecondCount)$'
go test -count=1 -tags testhooks -timeout 15m -run "$NEW" $D/docs > /tmp/new.out 2>&1; echo "=== new exit $? (must be 0) $(date +%T)"; show /tmp/new.out
control() { # name sed-expression
	sed -i "$2" $D/docs/block_index_pass.go; git diff --stat | cat; go test -count=1 -tags testhooks -timeout 15m -run "$NEW" $D/docs > "/tmp/$1.out" 2>&1; echo "=== control $1 exit $? (must be 1) $(date +%T)"; show "/tmp/$1.out"; git checkout -qf .
}
control always-lifted 's/if next == refs.LastBatchAlone {/if next != refs.EarlyBatch {/'
control never-lifted 's/if next == refs.LastBatchAlone {/if next == refs.EarlyBatch {/'
control not-split 's/Alone: s.blockPasses.of(artifactID).size != 0,/Alone: false,/'
for p in refs docs; do go test -json -count=1 -tags testhooks -timeout 90m $D/$p > /tmp/$p.json 2>&1; echo "=== $p exit $? $(date +%T)"; python3 /tmp/filter.py /tmp/$p.json; done
echo "=== all groups ran $(date +%T)"
