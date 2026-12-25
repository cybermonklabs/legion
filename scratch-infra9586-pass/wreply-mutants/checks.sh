#!/bin/bash
cd /legion/scratch/tmp/infra9586-reply/packages/envoy || exit 1
run() {
	echo "== $*"
	local start
	start=$(date +%s)
	"$@"
	echo "exit=$? took=$(($(date +%s) - start))s"
}
tables='^(TestTheReplyPathStateTable|TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing|TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife)$'
flags='^(TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement)$'
live='^(TestTheFirstConfirmationSettlesBeforeDialReturns|TestAHandGrantNarrowerThanTheInboxIsRefusedOnTheProbe|TestARefusalIsRecognisedByItsSubject|TestARedialedConnectionUnderARefusingGrantReadsRefused|TestARegrantInTheSameLifeReconnectsBeforeTheFenceOpens)$'
all='^(TestTheReplyPathStateTable|TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing|TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife|TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement|TestTheFirstConfirmationSettlesBeforeDialReturns|TestAHandGrantNarrowerThanTheInboxIsRefusedOnTheProbe|TestARefusalIsRecognisedByItsSubject|TestARedialedConnectionUnderARefusingGrantReadsRefused|TestARegrantInTheSameLifeReconnectsBeforeTheFenceOpens)$'
for step in "$@"; do
	case "$step" in
	tables) run env CGO_ENABLED=1 go test -count=1 -race -run "$tables" ./internal/bus/ ;;
	flags) run env CGO_ENABLED=1 go test -count=1 -race -run "$flags" ./internal/bus/ ;;
	live) run env CGO_ENABLED=1 go test -count=1 -race -run "$live" ./internal/bus/ ;;
	verbose)
		echo "== go test -count=1 -race -v -run $all ./internal/bus/"
		env CGO_ENABLED=1 go test -count=1 -race -v -run "$all" ./internal/bus/ 2>&1 | grep -E '^\s*(--- |ok|FAIL|PASS)'
		;;
	core) run go test -count=1 -run 'Core' ./internal/bus/ ;;
	rolelane) run go test -count=1 -run 'RoleLane' ./cmd/listener/ ;;
	vet) run go vet ./internal/bus/ ;;
	vet-natslive) run go vet -tags natslive ./internal/bus/ ;;
	vet-odatrace) run go vet -tags odatrace ./internal/bus/ ;;
	*) echo "unknown step $step" ;;
	esac
done
