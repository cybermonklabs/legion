#!/usr/bin/env bash
# people-layout-table.sh: the declaration, its verifier and the grants, both build modes
cd packages/envoy || exit 1
go build ./natslayout/... ./natsgrant ./natscred ./infra/core ./infra/gcp ./cmd/... || exit 1
P="./natslayout ./natslayout/reviewed ./natslayout/verify ./natsgrant ./natscred"
go vet -tags testhooks $P; a=$?
go vet $P; b=$?
go test -tags testhooks -count=1 -timeout 15m $P > /tmp/table.log 2>&1; c=$?
grep -vE '\[(DBG|TRC|INF)\]' /tmp/table.log | grep -E '^ *(--- FAIL|FAIL|ok|panic)|Error|expected|actual|extra|missing|^\s+\(|_test.go|^[+-]|messages|Messages' | cut -c1-500 | head -400
echo "vet with testhooks $a, without $b, tests $c"
exit $((a + b + c))
