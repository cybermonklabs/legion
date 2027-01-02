set -uo pipefail
cd /work/src/packages/envoy
D=internal/dispatch; P=$D/pmdoc; fail=0
step() { echo "== $*"; }
tests='^(TestMark|TestEachReading|TestEachMark|TestTheMarks|TestText|TestAText|TestAField|TestAQuote|TestATask|TestFootnoteLabels|TestStoredText|TestOpenMarks|TestNestedEmphasis|TestDisplayTreeVersion|TestSortMarks|TestADisplayRead|TestReadForDisplay|TestParseBounded|TestMeasureDocument|TestAWrite|TestMarkdownPast|TestEveryNode)'
short() { grep -E '^ *--- FAIL|^ok|^FAIL|^panic|^#|\.go:[0-9]+:[0-9]+:' | cut -c1-260 | head -${1:-30}; }
server() {
  go test -tags testhooks -count=1 ./$D/api/tests/conversations -run '^TestABlockWith' 2>&1 | cut -c1-900; a=${PIPESTATUS[0]}
  go test -tags testhooks -count=1 ./$D/api/tests/going -run '^TestTheFrameThatEndsAnAnswerCarriesTheTreeOfTheWholeAnswer$' 2>&1 | cut -c1-900; b=${PIPESTATUS[0]}
  go test -tags testhooks -count=1 ./$D/api/tests/documents -run 'BlockText|^TestADocumentWithManyCommentsOnAParagraphIsSentBackAndEdited$' 2>&1 | cut -c1-900; return $((a + b + PIPESTATUS[0]))
}
step vet; go vet -tags testhooks ./$P ./$D/itemblocks ./$D/api/core ./$D/api/tests/documents ./$D/api/tests/conversations ./$D/api/tests/going 2>&1 | grep -v '^go: '; [ "${PIPESTATUS[0]}" = 0 ] || fail=1
step gofmt; test -z "$(gofmt -l $P $D/api/tests)" || { gofmt -l $P $D/api/tests; fail=1; }
step unit; go test -tags testhooks -count=1 ./$P -run "$tests" > /work/tmp/unit 2>&1 || fail=1; cut -c1-1200 /work/tmp/unit | head -120
step server; server || fail=1
saved=$(mktemp -d); cp $P/elements.go $P/nesting.go $P/display.go "$saved/"
restore() { cp "$saved/elements.go" "$saved/nesting.go" "$saved/display.go" $P/; }
changed() { cmp -s $P/$1 "$saved/$1" && { echo "the control changed nothing"; fail=1; }; }
step 'control: marks weigh nothing'
sed -i 's/crowdingMarkWeight      = 1/crowdingMarkWeight      = 0/' $P/elements.go; changed elements.go
go test -tags testhooks -count=1 ./$P -run "$tests" 2>&1 | short; server 2>&1 | short; restore
step 'control: the attributes of spans weigh nothing'
sed -i 's/bytes += anchorBytes/bytes += 0 * anchorBytes/' $P/nesting.go; changed nesting.go
go test -tags testhooks -count=1 ./$P -run "$tests" 2>&1 | short; restore
step 'control: each text has the limit for itself'
sed -i 's/c.crowding, c.anchorBytes = crowding, bytes/_, _ = crowding, bytes/' $P/nesting.go; changed nesting.go
go test -tags testhooks -count=1 ./$P -run "$tests" 2>&1 | short; restore
step 'control: the marks of a stored document weigh too'
sed -i 's/marks: pc.Get(boundedMarksKey) != nil/marks: true/' $P/elements.go; changed elements.go
go test -tags testhooks -count=1 ./$P -run "$tests" 2>&1 | short; server 2>&1 | short; restore
step 'control: a display refuses the whole text'
sed -i 's/budget.elements.plainPastMarkLimits(root, body)/_ = budget/' $P/display.go; changed display.go
go test -tags testhooks -count=1 ./$P -run "$tests" 2>&1 | short; restore
step measure
cp /work/tmp/probe.go $P/private_pieces_test.go; cp /work/tmp/server-probe.go $D/api/tests/going/private_answer_test.go
for free in none 5; do
  if [ $free = none ]; then
    sed -i 's/crowdingMarkWeight      = 1/crowdingMarkWeight      = 0/' $P/elements.go; sed -i 's/bytes += anchorBytes/bytes += 0 * anchorBytes/' $P/nesting.go
  fi
  FREE=$free go test -tags testhooks -count=1 -timeout 30m -v ./$P -run '^TestPrivateCrowdedPieces$' 2>&1 | grep -E 'PIECES|FAIL|panic|private_' | cut -c1-400
  FREE=$free go test -tags testhooks -count=1 -timeout 30m -v ./$D/api/tests/going -run '^TestPrivateAnswerRequest$' 2>&1 | grep -E 'ANSWER|FAIL|panic|private_' | cut -c1-400
  restore
done
rm $P/private_pieces_test.go $D/api/tests/going/private_answer_test.go
step 'probes of the review'
cp /work/tmp/itemblocks_probe.go $D/itemblocks/zz_probe_test.go; cp /work/tmp/pmdoc_probe.go $P/zz_probe_test.go
ZZ_FULL=1 go test -count=1 -v -timeout 20m -run '^TestZZ' ./$D/itemblocks 2>&1 | grep -v '^=== ' | cut -c1-300
go test -count=1 -v -timeout 20m -run '^TestZZ' ./$P 2>&1 | grep -v '^=== ' | cut -c1-400
rm $D/itemblocks/zz_probe_test.go $P/zz_probe_test.go
step 'whole packages'
go test -tags testhooks -count=1 ./$P ./$D/itemblocks ./$D/texttrees ./$D/texttreefill ./$D/api/core/... ./$D/api/tests/going ./$D/api/tests/conversations ./$D/docs 2>&1 | grep -E '^(ok|FAIL|---|panic)|^    --- FAIL|_test.go:' | cut -c1-500
[ "${PIPESTATUS[0]}" = 0 ] || fail=1
echo "FAIL=$fail"; exit $fail
