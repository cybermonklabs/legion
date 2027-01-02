set -u
mkdir -p /work/rows
( cd packages/envoy; D=./internal/dispatch
echo "== vet"; go vet -tags testhooks $D/... > /work/rows/vet.log 2>&1; echo "vet exit $?"; grep -v '^go: downloading' /work/rows/vet.log | head -60
gofmt -l $D
go test -tags testhooks -count=1 -timeout 60m $D/api/tests/documents $D/api/tests/graph > /work/rows/documents.log 2>&1; echo "== documents and graph exit $?"
grep -aE '^(ok|FAIL|panic)|build failed' /work/rows/documents.log | cut -c1-160
grep -a -A25 -- '--- FAIL' /work/rows/documents.log | grep -av 'INFO dispatch\|WARN dispatch\|cloned from\|^ok ' | cut -c1-500 | head -160 )
(
set -u
mkdir -p /work/rows
cd packages/envoy; D=internal/dispatch/docs
go test -tags testhooks -count=1 ./$D -run '^(TestAQuestionsWordsGoThroughTheCodec|TestAQuoteFindsTheSamePlaceWithEitherCopy)$' > /work/rows/asis.log 2>&1; echo "== as it is exit $?"
one() { local n=$1 f=$2 a=$3 b=$4; cp $D/$f /tmp/keep.go
  [ "$(grep -cF -- "$a" $D/$f)" -ge 1 ] || { echo "NOT FOUND: $a"; return; }
  A="$a" B="$b" perl -0pi -e 's/\Q$ENV{A}\E/$ENV{B}/' $D/$f
  go test -tags testhooks -count=1 ./$D -run '^TestAQuestionsWordsGoThroughTheCodec$' > /work/rows/$n.log 2>&1; echo "== $n exit $?"; grep -a -A4 -- '--- FAIL: TestAQuestionsWordsGoThroughTheCodec/\|^#\|\.go:[0-9]*:[0-9]*: ' /work/rows/$n.log | grep -v 'INFO\|WARN\|cloned' | cut -c1-300 | head -14; cp /tmp/keep.go $D/$f; }
one edit ask_block_text.go 'editAsk(ctx, s.codec, block, edit)' 'editAsk(ctx, doctext.Go(), block, edit)'
one original ask_block_text.go 'original, err := questionMarkdownOf(ctx, s.codec, block.node)' 'original, err := questionMarkdownOf(ctx, doctext.Go(), block.node)'
one saved ask_block_text.go 'markdown, err := questionMarkdownOf(ctx, s.codec, block.node)' 'markdown, err := questionMarkdownOf(ctx, doctext.Go(), block.node)'
git status --short | head
)
echo "== end"
