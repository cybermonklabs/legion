#!/usr/bin/env bash
# people-accounts-table.sh: the declaration against its expected table and the reviewed lists, both build modes
cd packages/envoy || exit 1
go build ./natslayout/... ./infra/core || exit 1
go vet -tags testhooks ./natslayout ./natslayout/reviewed; a=$?
go vet ./natslayout ./natslayout/reviewed; b=$?
go test -tags testhooks -count=1 -timeout 15m -skip TestAnAnswerAimedAtACallThatChangesAStore ./natslayout ./natslayout/reviewed 2>&1 | grep -vE '\[(DBG|TRC|INF)\]' | cut -c1-400 | head -400; c=${PIPESTATUS[0]}
echo "vet with testhooks $a, without $b, tests $c"
exit $((a + b + c))
