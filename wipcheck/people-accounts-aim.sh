#!/usr/bin/env bash
# people-accounts-aim.sh: an answer aimed at a crossing, on three servers. The package's other tests are taken away in this copy.
cd packages/envoy || exit 1
find natslayout -maxdepth 1 -name '*_test.go' ! -name aimed_answer_live_test.go ! -name crossing_once_live_test.go -delete
go test -tags testhooks -count=1 -timeout 20m -run 'TestAnAnswerAimedAtACallThatChangesAStore|TestAMessageOfClientsArrivesOnceBesideTodaysStores' -v ./natslayout/ > /tmp/aim.log 2>&1; status=$?
grep -oE '(ROW|TOTAL)\|.*' /tmp/aim.log | sort | cut -c1-230
grep -vE '(ROW|TOTAL)\||^=== |\[(DBG|TRC|INF)\]' /tmp/aim.log | cut -c1-600 | tail -80
exit $status
