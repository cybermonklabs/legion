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
t='TestASearchThatLeftWordsOutOrAnsweredDegradedIsGivenToTheCardAsIncomplete'
show() { grep -E '^\s*--- (FAIL|PASS)|_test.go:[0-9]+|^(ok|FAIL)|panic|\.go:[0-9]+:[0-9]+' | cut -c1-260 | sed -n 1,40p; }
echo "== red: the card reads degraded alone"
swap internal/dispatch/api/going/going_routes.go 'Incomplete: found.Degraded != "" || found.Query.WordsLeftOut > 0' 'Incomplete: found.Degraded != ""'
go test -count=1 -v -run "$t" ./internal/dispatch/api/going/ 2>&1 | show
git checkout HEAD -- internal/ && git status --short
echo "== green"
go vet ./internal/dispatch/api/going/ && echo vet ok
go test -count=1 -v -run "$t" ./internal/dispatch/api/going/ 2>&1 | show
go test -count=1 -run 'TestTheCardOfAQuestionThatGeneralKnowledgeAloneAnswersHandsItOnWithoutAModelCall' ./going/ 2>&1 | show
