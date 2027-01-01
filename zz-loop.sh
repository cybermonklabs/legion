rm -f zz-loop.sh; cd packages/envoy
go test -count=1 -tags testhooks -timeout 20m ./internal/dispatch/refs -run 'TestTheKeptAskCountAnswersAsTheLiveStatementAfterEachChange/TRUNC' 2>&1 | grep -aE "^(ok|FAIL|#|panic)|--- |_test.go:[0-9]+: " | grep -v "cloned from" | cut -c1-400
