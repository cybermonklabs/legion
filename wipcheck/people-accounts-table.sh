#!/usr/bin/env bash
# people-accounts-table.sh: the declaration, its verifier and the grants beside them, both build modes; then what the verifier says of the first file
cd packages/envoy || exit 1
go build ./natslayout/... ./natsgrant ./infra/core || exit 1
P="./natslayout ./natslayout/reviewed ./natslayout/verify ./natsgrant"
go vet -tags testhooks $P; a=$?
go vet $P; b=$?
go test -tags testhooks -count=1 -timeout 15m -skip "TestAnAnswerAimedAtACallThatChangesAStore|TestAMessageOfClientsArrivesOnceBesideTodaysStores" $P > /tmp/table.log 2>&1; c=$?
grep -vE '\[(DBG|TRC|INF)\]' /tmp/table.log | cut -c1-600 | head -500
echo "vet with testhooks $a, without $b, tests $c"
exit $((a + b + c))
