#!/usr/bin/env bash
# people-layout-table.sh: the declaration, its verifier, the grants and the auth service's placement, both build modes
cd packages/envoy || exit 1
go build ./... || exit 1
P="./natslayout ./natslayout/reviewed ./natslayout/verify ./natsgrant ./natscred"
go vet -tags testhooks $P ./internal/cipher/natscallout; a=$?
go vet $P ./internal/cipher/natscallout; b=$?
go test -tags testhooks -count=1 -timeout 15m $P ${MORE:-} > /tmp/table.log 2>&1; c=$?
go test -tags testhooks -count=1 -timeout 15m -run 'Tag|Step|Place|Layout|Carried' ./internal/cipher/natscallout > /tmp/callout.log 2>&1; d=$?
cat /tmp/table.log /tmp/callout.log | grep -vE '\[(DBG|TRC|INF)\]' | grep -E '^ *(--- FAIL|FAIL|ok|panic)|Error|expected|actual|extra|missing|^\s+\(|_test.go|^[+-]|messages|Messages|refus' | cut -c1-500 | head -400
echo "vet with testhooks $a, without $b, tests $c, placement $d"
exit $((a + b + c + d))
