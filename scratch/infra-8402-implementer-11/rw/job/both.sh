set -u
cd packages/envoy
D=./internal/dispatch
quiet() { grep -v "^go: downloading" | tail -${1:-60}; }
echo "== vet"
go vet -tags testhooks $D/... ./cmd/dispatch/... 2>&1 | quiet 80; echo "vet exit ${PIPESTATUS[0]}"
go vet $D/docs $D/reviewer $D/pmdoc $D/api/asks $D/api/graph/... 2>&1 | quiet 20; echo "plain vet exit ${PIPESTATUS[0]}"
gofmt -l $D; echo "gofmt listed"
echo "== small"
go test -tags testhooks -count=1 $D/doctext/... $D/pmdoc $D/reviewer 2>&1 | quiet
run='^(TestAQuestionsWordsGoThroughTheCodec|TestAQuestionThatReadsBackWithTheSameWordsIsTaken|TestADecidedWordingWithoutAnAnswerIsPutBackLater|TestAQuoteFindsTheSamePlaceWithEitherCopy|TestAQuoteIsSoughtInTheDocumentAsItStandsAfterTheReading|TestAQuoteThatNobodyReadIsNotRefusedAsNotFound)$'
echo "== new tests"
go test -tags testhooks -count=1 -json $D/docs -run "$run" > /tmp/new.json; echo "new tests exit $?"
scripts/database-skips.sh --report /tmp/new.json --package github.com/sjawhar/envoy/internal/dispatch/docs "-run=$run" 2>&1 | tail -5
grep -a '"Action":"output"' /tmp/new.json | grep -a -v 'PAUSE\|CONT' | sed 's/.*"Output":"//; s/\\n"}$//' | grep -a -- '--- FAIL\|_test.go\|panic\|want' | head -60
echo "== docs"
go test -tags testhooks -count=1 -timeout 40m $D/docs 2>&1 | quiet 90
echo "== api"
go test -tags testhooks -count=1 -timeout 40m $D/api/tests/graph $D/api/tests/asks $D/api/tests/conversations $D/api/tests/writes $D/api/tests/legion $D/api/tests/plain 2>&1 | quiet 90
echo "== end"
