#!/usr/bin/env bash
# people-accounts-aim.sh: an answer aimed at a crossing, on three servers. The package's other tests are taken away in this copy.
cd packages/envoy || exit 1
find natslayout -maxdepth 1 -name '*_test.go' ! -name aimed_answer_live_test.go -delete
go test -tags testhooks -count=1 -timeout 20m -run TestAnAnswerAimedAtACallThatChangesAStore -v ./natslayout/ > /tmp/aim.log 2>&1; status=$?
grep -oE 'ROW\|.*' /tmp/aim.log | sort
grep -vE 'ROW\||\[(DBG|TRC|INF)\]' /tmp/aim.log | cut -c1-600 | tail -80
exit $status
