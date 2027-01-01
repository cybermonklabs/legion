#!/usr/bin/env bash
# people-layout-rules.sh: the verifier's rules at native and the live tests of the new servers
cd packages/envoy || exit 1
go vet -tags testhooks ./natslayout/... || exit 1
go test -tags testhooks -count=1 -timeout 15m ./natslayout/... > /tmp/rules.log 2>&1; a=$?
cd infra; go vet -tags testhooks ./core; v=$?
go test -tags testhooks -count=1 -timeout 15m -run 'AtNative$|^TestAReportNamesWho' ./core > /tmp/live.log 2>&1; b=$?
cat /tmp/rules.log /tmp/live.log | grep -vE '\[(DBG|TRC|INF|WRN)\]' | grep -E '^ *(--- FAIL|FAIL|ok|panic)|Error|expected|actual|extra|missing|^\s+\(|_test.go|^[+-]|messages|Messages|refus|answer' | cut -c1-600 | head -400
echo "rules $a, vet $v, live $b"
exit $((a + v + b))
