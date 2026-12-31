#!/usr/bin/env bash
# people-replies-term2.sh: vet, every test that reads a receive term four times, and the three faults of receive_term.go
set -uo pipefail
bad=0
names=$(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' packages/envoy/cmd/listener/receive_{ended_wait,lease_answers,settle,stop}_test.go | paste -sd'|')
names="$names|TestADurableKeptAtAnAddress.*|TestADurableAtAnAddress.*|TestACopyThatComesAfterALostAnswer.*|TestAListenerThatCannotHear.*"
(cd packages/envoy && go vet ./cmd/listener/ && go vet -tags testhooks ./cmd/listener/) || exit 1
echo "== vet green"
(cd packages/envoy && go test -count=4 -v -timeout 30m -run "^($names)\$" ./cmd/listener/) >/tmp/term.log 2>&1; status=$?
echo "== go test -count=4 exit $status: $(grep -cE '^--- PASS' /tmp/term.log) passed, $(grep -cE '^--- FAIL' /tmp/term.log) failed, $(grep -cE '^--- SKIP' /tmp/term.log) skipped"
echo "== the new row: $(grep -cE '^ +--- PASS: .*/beside-a-new-message-under-its-number' /tmp/term.log) passed"
grep -aE '^ *(--- FAIL|--- SKIP|ok|FAIL|panic)|UNKNOWN|_test.go:[0-9]+|\.go:[0-9]+:[0-9]+:' /tmp/term.log | grep -v 'fault active' | cut -c1-420 | head -40
[ "$status" = 0 ] || bad=1
bash wipcheck/why.sh nats-listener-copy-known-by-its-number-alone nats-listener-copy-after-the-answer-dropped nats-listener-copy-of-a-move-handled 2>&1 | cut -c1-500 | tail -n 20
[ "${PIPESTATUS[0]}" = 0 ] || bad=1
echo "ALL bad=$bad"; exit "$bad"
