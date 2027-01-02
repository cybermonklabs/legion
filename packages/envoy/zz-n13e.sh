set -u
show() { grep -E '^\s*--- (FAIL|PASS)|_test.go:[0-9]+|^(ok|FAIL)|panic|\.go:[0-9]+:[0-9]+' | cut -c1-300 | sed -n 1,40p; }
base=a8697f594e58
go mod download >/dev/null 2>&1
echo "== red: answer_numbers.go of $base"
git checkout $base -- going/answer_numbers.go
go test -count=1 -v -run 'TestNumberFormsGivesEachNumberAsItIsWritten' ./going/ 2>&1 | show
go test -count=1 -v -run 'TestATableThatTheWriterMakesHoldsOnlyNumbersThatDispatchComputed|TestATableThatTheWriterMakesTakesNoNumberFromAnIDOrATime' ./going/question/ 2>&1 | show
git checkout HEAD -- going/
echo '== red: the pattern that took bold text'
sed -i 's/|\\b\[A-Za-z\]\[A-Za-z0-9\]\*_\\w+\\b|/|\\b\\w+_\\w+\\b|/' going/answer_numbers.go
grep -c 'b\\w+_' going/answer_numbers.go
go test -count=1 -v -run 'TestATableThatTheWriterMakesHoldsOnlyNumbersThatDispatchComputed' ./going/question/ 2>&1 | show
git checkout HEAD -- going/
git status --short
echo "== green"
go vet ./going/ ./going/question/ && echo vet ok
go test -count=1 -v -run 'TestNumberFormsGivesEachNumberAsItIsWritten|TestATableThatTheWriterMakes' ./going/ ./going/question/ 2>&1 | show
go test -count=2 ./going/question/ ./going/ 2>&1 | grep -E -A4 -- '--- FAIL|_test.go:[0-9]+|^(ok|FAIL)|panic' | cut -c1-300 | sed -n 1,40p
