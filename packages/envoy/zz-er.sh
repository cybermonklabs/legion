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
empty='TestAReadThatAnswersWithAnEmptyListIsGivenAsAnAnswerAndAFailedOneIsNot'
show() { grep -E '^\s*--- (FAIL|PASS)|_test.go:[0-9]+|^(ok|FAIL)|panic' | cut -c1-300 | sed -n 1,30p; }
echo "== red empty 1: the old fact of an empty read, and the counts dropped"
swap going/question/catalogue.go '	if len(items) == 0 {
		r.a.facts = append(r.a.facts, answeredRead(label)+", and the list it reads is empty: Dispatch holds no such record now. This is an answer, not a read that failed.")
	}' '	if len(items) == 0 {
		r.a.facts = append(r.a.facts, fmt.Sprintf("The read %q holds no record.", label))
		return
	}'
go test -count=1 -v -run "$empty" ./going/question/ 2>&1 | show
git checkout HEAD -- going/question/catalogue.go
echo "== red empty 2: the new fact, the counts still dropped"
swap going/question/catalogue.go 'This is an answer, not a read that failed.")
	}' 'This is an answer, not a read that failed.")
		return
	}'
go test -count=1 -v -run "$empty" ./going/question/ 2>&1 | show
git checkout HEAD -- going/question/catalogue.go
git status --short
echo "== green"
go test -count=1 -v -run "$empty" ./going/question/ 2>&1 | show
echo "== changeplan at the line's going/question (control: is the walk failure the line's own?)"
git checkout 8af7b0b9f0ea -- going/question
go test -count=1 -run 'TestEveryWriteOfTheCatalogue|TestEveryQuestionOfEveryWrite' ./internal/dispatch/changeplan/ 2>&1 | grep -E -- '--- FAIL|^(ok|FAIL)' | sed -n 1,10p
git checkout HEAD -- going/question
rm -f going/question/emptyread_test.go.orig
git status --short
