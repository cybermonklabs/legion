#!/usr/bin/env bash
# people-replies-term.sh BASE: vet, every test that reads a receive term four times and once with the race detector, the faults of receive_term.go and of the unheard address, then the tester's cases
set -uo pipefail
bad=0
show='^ *(--- FAIL|--- SKIP|ok|FAIL|PASS|panic)|UNKNOWN|_test.go:[0-9]+|DATA RACE|\.go:[0-9]+:[0-9]+:'
names=$(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' packages/envoy/cmd/listener/receive_{ended_wait,lease_answers,settle,stop}_test.go | paste -sd'|')
names="$names|TestADurableKeptAtAnAddress.*|TestADurableAtAnAddress.*|TestACopyThatComesAfterALostAnswer.*|TestAListenerThatCannotHear.*"
echo "== $(tr '|' '\n' <<<"$names" | wc -l) test names"
(cd packages/envoy && go vet ./cmd/listener/ && go vet -tags testhooks ./cmd/listener/) || exit 1
echo "== vet green"
for mode in "-count=4" "-race -count=1"; do
	# shellcheck disable=SC2086
	(cd packages/envoy && go test $mode -v -timeout 30m -run "^($names)\$" ./cmd/listener/) >/tmp/term.log 2>&1; status=$?
	echo "== go test $mode exit $status: $(grep -cE '^--- PASS' /tmp/term.log) passed, $(grep -cE '^--- FAIL' /tmp/term.log) failed, $(grep -cE '^--- SKIP' /tmp/term.log) skipped"
	grep -aE "$show" /tmp/term.log | cut -c1-420 | head -60
	[ "$status" = 0 ] || bad=1
done
[ "$bad" = 0 ] || exit 1
bash wipcheck/why.sh nats-listener-copy-after-the-answer-dropped nats-listener-copy-of-a-move-handled nats-listener-unheard-address-taken 2>&1 | cut -c1-500 | tail -n 20
[ "${PIPESTATUS[0]}" = 0 ] || bad=1
bash wipcheck/people-replies-tester.sh "$1" tester || bad=1
echo "ALL bad=$bad"; exit "$bad"
