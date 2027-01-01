rm -f zz-loop.sh; cd packages/envoy
go test -c -tags testhooks -o /tmp/store.test ./internal/dispatch/store && cd internal/dispatch/store
/tmp/store.test -test.count=1 -test.parallel 5 -test.timeout 12m -test.run 'TestTheKeyFillEndsBesideAnAnswerWhoseAgentIsNotNamed' > /dev/null 2>&1
/tmp/store.test -test.count=25 -test.parallel 12 -test.timeout 12m -test.failfast -test.run 'TestTheKeyFillEndsBesideAnAnswerWhoseAgentIsNotNamed|TestTheEventOfAReply|TestEveryKeyFillIsTimedByOneRoot' > /tmp/o.log 2>&1; echo "exit $?"; grep -cE "^--- PASS: TestTheKeyFillEndsBeside" /tmp/o.log; grep -E "^ *--- FAIL|unsourced_plain_test.go:[0-9]+:|^(ok|FAIL|PASS)" /tmp/o.log | cut -c1-500 | head -20
