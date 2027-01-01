rm -f zz-loop.sh; cd packages/envoy
run() { n=$1; shift; echo "== $n"; go test -count=1 -tags testhooks -timeout 8m -parallel 5 "$@" > /tmp/o.log 2>&1; echo "exit $?"; grep -E "^ *--- FAIL|^(ok|FAIL|panic)" /tmp/o.log | sort -u | head -20; grep -E "[a-z_]+_test.go:[0-9]+:" /tmp/o.log | grep -vE "storetest: |level=(INFO|WARN|DEBUG)|control:" | cut -c1-420 | sort -u | head -12; }
run refs ./internal/dispatch/refs -run 'TestAWriterMentionsAnIssueThatTheyDoNotSee|TestAWriterRecordsADecisionByNodesThatTheyDoNotSee|TestTheStatesOfAnOwnersBlocksReadNoOtherOwnersWindows'
run access ./internal/dispatch/api/tests/access -run 'TestEachAccessReadOfARequestIsOnItsOpenTimer'
