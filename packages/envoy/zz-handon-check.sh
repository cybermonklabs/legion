set -u
swap() {
  python3 -I - "$1" "$2" "$3" <<'EOF'
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, (path, old)
open(path, "w").write(text.replace(old, new))
EOF
}
card='TestTheCardOfAQuestionThatGeneralKnowledgeAloneAnswersHandsItOnWithoutAModelCall'
full='TestAQuestionThatSoundsGeneralReadsDispatchWhereAHitSaysSomethingOfIt'
echo "== red: the card hands on without asking of its hits"
swap going/answerer.go '	if look.General && !look.Records && !run.heldByHits(ctx) {' '	if look.General && !look.Records {'
go test -count=1 -run "$card" ./going/ 2>&1 | grep -E '_test.go:[0-9]+|^(ok|FAIL|\s*---)' | cut -c1-260
git checkout HEAD -- going/answerer.go
echo "== red: the full answer leaves a general-sounding question to general knowledge without asking of its hits"
swap going/question/answer.go '	if a.look.generalOnly() && (a.searchMatches() || a.hitsHold(ctx)) {' '	if a.look.generalOnly() && a.searchMatches() {'
go test -count=1 -run "$full" ./going/question/ 2>&1 | grep -E '_test.go:[0-9]+|^(ok|FAIL|\s*---)' | cut -c1-260
git checkout HEAD -- going/question/answer.go
git status --short
echo "== green"
go vet ./going/ ./going/question/ ./internal/dispatch/api/going/ && echo vet ok
go test -count=1 -v -run "$card|$full|TestTheCardsHitsAreAskedOfWithWhatTheSearchGaveOfThem|TestAQuestionWhoseWordsASearchedTitleHoldsReadsDispatchThoughItSoundsGeneral" ./going/ ./going/question/ 2>&1 | grep -E '^(\s*--- |ok|FAIL)|_test.go:[0-9]+' | cut -c1-300
go test -count=1 ./going/question/ ./going/ ./internal/dispatch/goingagent/ ./cmd/going-eval/ 2>&1 | grep -E -A3 -- '--- FAIL|_test.go:[0-9]+|^(ok|FAIL)' | cut -c1-300 | sed -n 1,40p
go test -count=1 -run 'XXX_compile_only' ./internal/dispatch/api/going/ 2>&1 | tail -n 2
echo "== the server"
go build -tags testhooks -o "$OUT/envoy-dispatch" ./cmd/dispatch && echo server built
