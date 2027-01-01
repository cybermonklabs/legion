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
t='TestARecordsSearchChoosesItsWordsUnderTheFirstDecisionsRuleOnEarlierTurns'
echo "== red: the records path's outside question without the rule on earlier turns"
swap going/question/outside.go '			asked += " " + earlierSearchRule' '			asked += ""'
go test -count=1 -run "$t" ./going/question/ 2>&1 | grep -E '_test.go:[0-9]+|^(ok|FAIL|\s*---)' | cut -c1-300
git checkout HEAD -- going/question/outside.go
git status --short
echo "== green"
go vet ./going/question/ && echo vet ok
go test -count=1 -v -run "$t|TestAGeneralSearchSendsAnEarlierTurnOnlyWhenTheFirstDecisionChoosesIt|TestTheWordsOfASearchAreThePersonsOwn" ./going/question/ 2>&1 | grep -E '^(\s*--- |ok|FAIL)|_test.go:[0-9]+' | cut -c1-300
go test -count=1 ./going/question/ ./going/ ./internal/dispatch/goingagent/ ./cmd/going-eval/ 2>&1 | grep -E -A3 -- '--- FAIL|_test.go:[0-9]+|^(ok|FAIL)' | cut -c1-300 | sed -n 1,40p
echo "== the live harness"
go test -c -o "$OUT/question.test" ./going/question/ && echo harness built
