#!/bin/bash
cd /legion/scratch/tmp/infra9586-reply/packages/envoy || exit 1
bus=/legion/scratch/tmp/infra9586-reply/packages/envoy/internal/bus
m=/legion/scratch/tmp/wreply-LE8Y/mutants
mutant() {
	local name=$1 file=$2 run=$3
	printf '{"Replace":{"%s":"%s"}}' "$bus/$file" "$m/$name/$file" >"$m/$name/overlay.json"
	echo "== mutant $name ($file), -run $run"
	go test -count=1 -overlay "$m/$name/overlay.json" -run "$run" ./internal/bus/ 2>&1 |
		grep -E '^(--- |ok|FAIL|panic)|_test\.go:[0-9]+:' | head -30
}
for name in "$@"; do
	case "$name" in
	m29) mutant m29 reply_path.go '^TestTheReplyPathStateTable$' ;;
	m31) mutant m31 reply_path.go '^TestTheReplyPathStateTable$' ;;
	m34) mutant m34 reply_path.go '^(TestTheReplyPathStateTable|TestARegrantInTheSameLifeReconnectsBeforeTheFenceOpens)$' ;;
	m35) mutant m35 reply_path.go '^TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife$' ;;
	flusherr) mutant flusherr reply_path.go '^TestTheReplyPathStateTable$' ;;
	flushfirst) mutant flushfirst reply_path.go '^TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing$' ;;
	installed-dialedup) mutant installed-dialedup nats.go '^(TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement)$' ;;
	began-first) mutant began-first nats.go '^(TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement)$' ;;
	redial) mutant redial nats.go '^TestARedialedConnectionUnderARefusingGrantReadsRefused$' ;;
	*) echo "unknown mutant $name" ;;
	esac
done
