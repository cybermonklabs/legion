set -u
cd packages/envoy
D=./internal/dispatch
quiet() { grep -v "^go: downloading" | tail -${1:-60}; }
run='^(TestAQuestionsWordsGoThroughTheCodec|TestAQuestionThatReadsBackWithTheSameWordsIsTaken|TestADecidedWordingWithoutAnAnswerIsPutBackLater)$'
go test -tags testhooks -count=1 -json $D/docs -run "$run" > /tmp/new.json 2>/tmp/new.err; echo "new tests exit $?"; tail -5 /tmp/new.err
scripts/database-skips.sh --report /tmp/new.json --package github.com/sjawhar/envoy/internal/dispatch/docs "-run=$run" 2>&1 | tail -5
grep -a '"Action":"output"' /tmp/new.json | grep -a -v 'PAUSE\|CONT' | sed 's/.*"Output":"//; s/\\n"}$//' | grep -a -- '---\|ask_markdown\|panic\|want' | head -60
go test -tags testhooks -count=1 $D/reviewer $D/doctext/... 2>&1 | quiet
echo "== end"
