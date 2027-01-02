set -u
cd packages/envoy
env | cut -d= -f1 | grep -i 'DATABASE_URL\|_DSN' | tr '\n' ' '; echo
D=./internal/dispatch
echo "== vet"
go vet -tags testhooks $D/docs $D/doctext/... $D/pmdoc $D/reviewer $D/api/asks $D/api/graph/... $D/api/apitest/testserver $D/api/tests/asks $D/api/tests/graph $D/api/tests/legion $D/api/tests/writes 2>&1 | grep -v "^go: downloading" | tail -60
echo "vet exit ${PIPESTATUS[0]}"
go vet $D/docs $D/reviewer $D/api/asks $D/api/graph/... 2>&1 | grep -v "^go: downloading" | tail -20
echo "plain vet exit ${PIPESTATUS[0]}"
echo "== small"
go test -tags testhooks -count=1 $D/doctext/... 2>&1 | tail -40
go test -tags testhooks -count=1 $D/pmdoc -run 'Plain|Element|Ask' 2>&1 | tail -20
echo "== docs"
run='^(TestAQuestionsWordsGoThroughTheCodec|TestAQuestionThatReadsBackWithTheSameWordsIsTaken|TestADecidedWordingWithoutAnAnswerIsPutBackLater)$'
go test -tags testhooks -count=1 -json $D/docs -run "$run" > /tmp/new.json; echo "new tests exit $?"
scripts/database-skips.sh --report /tmp/new.json --package github.com/sjawhar/envoy/internal/dispatch/docs "-run=$run" | tail -5
grep -a '"Action":"output"' /tmp/new.json | grep -a -v 'PAUSE\|CONT' | sed 's/.*"Output":"//; s/\\n"}$//' | grep -a -- '---\|ask_markdown\|panic\|want' | head -60
echo "== docs, each ask test"
go test -tags testhooks -count=1 $D/docs -run 'Ask|Decid|Decision|Option|Question|Parcel|Wording|Plain' 2>&1 | tail -80
echo "== reviewer and api"
go test -tags testhooks -count=1 $D/reviewer $D/api/tests/graph $D/api/tests/asks 2>&1 | tail -60
go test -tags testhooks -count=1 $D/api/tests/writes -run 'Rewrite|Define|Pending' 2>&1 | tail -40
go test -tags testhooks -count=1 $D/api/tests/legion -run 'Delegat|Attribution' 2>&1 | tail -20
echo "== end"
