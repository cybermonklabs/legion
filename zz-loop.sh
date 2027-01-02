set -u
rm -f zz-loop.sh; cd packages/envoy
echo "== vet"; go vet -tags testhooks ./internal/dispatch/... 2>&1 | grep -v '^#\|^go: down' | cut -c1-240 | sort -u | head; echo "== vet mp"; go vet -tags testhooks,multiprocess ./... 2>&1 | grep -v '^#\|^go: down' | cut -c1-240 | sort -u | head
T=internal/dispatch/api/tests
go test -tags testhooks ./$T/sight -run 'TestATokenReadsNoDirectConversation|TestATokenReadsNoAnswers|TestEveryPart|TestSightWrite' -count=1 2>&1 | grep -E "^(ok|FAIL|---|panic)|^ +[a-z_]+_test.go" | cut -c1-400 | head -20
go test -tags testhooks ./$T/conversations -run 'Saved|AnAnswerLeaves|AReplysEvent|Limited' -count=1 2>&1 | grep -E "^(ok|FAIL|---|panic)|^ +[a-z_]+_test.go" | cut -c1-400 | head -30
go test -tags testhooks ./$T/rest -run 'List' -count=1 2>&1 | grep -E "^(ok|FAIL|---|panic)|^ +[a-z_]+_test.go" | cut -c1-400 | head -30
go test -tags testhooks ./$T/routes -run 'Former|OpenAPI|ClosedSet|Repeat|Caller|PostWriter|FirstCommit|Going' -count=1 -timeout 25m 2>&1 | grep -E "^(ok|FAIL|---|panic)|^ +[a-z_0-9]+_test.go" | cut -c1-400 | head -40
go test -tags testhooks ./$T/access -run 'AnswersAsToAnAgentNobodyKnows|FailedDeliverysReason|DirectPost' -count=1 -timeout 20m 2>&1 | grep -E "^(ok|FAIL|---|panic)|^ +[a-z_0-9]+_test.go" | cut -c1-400 | head -30
