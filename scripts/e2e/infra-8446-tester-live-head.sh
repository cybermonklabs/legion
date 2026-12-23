#!/usr/bin/env bash
# infra-8446-tester-live-head.sh: one arm of INFRA-8446's live checks at the hand-off head 08ff09c0ba84, run by its
# tester on a scratch branch of cybermonklabs/legion that is never opened as a pull request and
# never merged, on a GitHub-hosted runner through .github/workflows/e2e.yaml, which gives it Docker
# and the PostgreSQL service.
#
# This arm: the head unchanged (08ff09c0ba84). TestARelaySocketRefusesAnotherSessionsSubjects runs three times and must pass each: wrongsub's and B_X's head run and the test's head pass. Each other natslive test this pull request changes runs once by name and must pass, and so does each internal/bus test that skips itself under gVisor, with no skip.
#
# Each run's whole output goes to <test>.<n>.log in RELAY_SOCKET_LIVE_EVIDENCE_DIR. Before its go
# test call each log prints the process GOFLAGS, `go env GOFLAGS`, whether ENVOY_TEST_BINARIES and
# ENVOY_TEST_GO_OVERLAY are set (this script unsets all three, so no -race and no planted overlay
# reaches a run or the child listener it builds), TESTCONTAINERS_RYUK_DISABLED, which the
# listener's natslive target inherits and CI sets to true, `go version`, and the go test command
# line itself (set -x). verdicts.txt holds one line per run. The script exits 0 only when every
# run reads as its row expects.
set -uo pipefail

arm=head
evidence=${RELAY_SOCKET_LIVE_EVIDENCE_DIR:?e2e.yaml sets it from the evidence_variable of this row}
mkdir -p "$evidence"
export BROKER_TEST_DATABASE_URL=${BROKER_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:?}}
export DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}
export TESTCONTAINERS_RYUK_DISABLED=true
unset GOFLAGS ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY

root=$(cd "$(dirname "$0")/../.." && pwd)
head=$(git -C "$root" rev-parse HEAD)
echo "$head" >"$evidence/head.txt"
failed=0

# run <package dir> <tags or -> <test> <timeout> <n> <pass|fail> <recorded text or -> <guard ERE or ->
run() {
	local pkg=$1 tags=$2 test=$3 timeout=$4 n=$5 expect=$6 recorded=$7 guard=$8
	local log=$evidence/$test.$n.log args code passes fails skips text forced panics verdict
	args=(test -count=1 -v -timeout "$timeout" -run "^$test\$" .)
	[ "$tags" = - ] || args=(test -tags "$tags" -count=1 -v -timeout "$timeout" -run "^$test\$" .)
	(
		printf 'head %s, arm %s, %s run %s, start %s\n' "$head" "$arm" "$test" "$n" "$(date -u +%FT%TZ)"
		printf 'GOFLAGS=%s\n' "${GOFLAGS-<unset>}"
		printf 'go env GOFLAGS=%s\n' "$(cd "$root/packages/envoy" && go env GOFLAGS)"
		printf 'ENVOY_TEST_BINARIES=%s\n' "${ENVOY_TEST_BINARIES-<unset>}"
		printf 'ENVOY_TEST_GO_OVERLAY=%s\n' "${ENVOY_TEST_GO_OVERLAY-<unset>}"
		printf 'TESTCONTAINERS_RYUK_DISABLED=%s\n' "$TESTCONTAINERS_RYUK_DISABLED"
		printf '%s\n' "$(go version)"
		cd "$root/packages/envoy/$pkg" || exit 2
		set -x
		go "${args[@]}"
	) >"$log" 2>&1
	code=$?
	passes=$(grep -c "^--- PASS: $test (" "$log")
	fails=$(grep -c "^--- FAIL: $test (" "$log")
	skips=$(grep -c "^--- SKIP: $test (" "$log")
	text=0
	[ "$recorded" = - ] || text=$(grep -cF -- "$recorded" "$log")
	forced=0
	[ "$guard" = - ] || forced=$(grep -cE -- "$guard" "$log")
	panics=$(grep -cE '^(panic:|fatal error:)' "$log")
	verdict=unexpected
	if [ "$panics" -eq 0 ] && [ "$skips" -eq 0 ] && { [ "$guard" = - ] || [ "$forced" -eq 1 ]; }; then
		if [ "$expect" = fail ] && [ "$code" -eq 1 ] && [ "$fails" -eq 1 ] && [ "$passes" -eq 0 ] && [ "$text" -gt 0 ]; then
			verdict=expected
		elif [ "$expect" = pass ] && [ "$code" -eq 0 ] && [ "$passes" -eq 1 ] && [ "$fails" -eq 0 ]; then
			verdict=expected
		fi
	fi
	[ "$verdict" = expected ] || failed=1
	printf 'infra-8446-live: %s %s run %d: go test exit %d, PASS %d, FAIL %d, SKIP %d, recorded text %d, guard %d, panics %d: %s (want %s)\n' \
		"$arm" "$test" "$n" "$code" "$passes" "$fails" "$skips" "$text" "$forced" "$panics" "$verdict" "$expect" | tee -a "$evidence/verdicts.txt"
	grep -E -- '^(=== RUN|--- |    --- |ok|FAIL|PASS|panic:|\+ go )' "$log"
	[ "$recorded" = - ] || grep -F -- "$recorded" "$log"
	[ "$guard" = - ] || grep -E -- "$guard" "$log"
}

run cmd/listener natslive TestARelaySocketRefusesAnotherSessionsSubjects 10m 1 pass - -
run cmd/listener natslive TestARelaySocketRefusesAnotherSessionsSubjects 10m 2 pass - -
run cmd/listener natslive TestARelaySocketRefusesAnotherSessionsSubjects 10m 3 pass - -
run cmd/listener natslive TestAProbeOfASocketSessionReadsConnected 15m 1 pass - -
run cmd/listener natslive TestARelaySocketCarriesFramesAndReceiptsUnderTheEdgeGrant 15m 1 pass - -
run cmd/listener natslive TestAnOpenSocketClosesWhenItsPersonIsHeld 15m 1 pass - -
run cmd/listener natslive TestAnOpenSocketClosesWhenItsPersonsDeadlinePasses 15m 1 pass - -
run cmd/listener natslive TestAnOpenSocketClosesWhenItsTokenExpires 15m 1 pass - -
run cmd/listener natslive TestAnOpenSocketClosesWhenItsPersonLosesTheProject 15m 1 pass - -
run cmd/listener natslive TestAnEdgeReadsNoScopeFromAForgedSessionRecord 15m 1 pass - -
run internal/bus - TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite 15m 1 pass - -
run internal/bus - TestAKeyValueSizeDiagnosticDoesNotWaitForAStalledWrite 15m 1 pass - -
run internal/bus - TestASeverDoesNotWaitForACallerHoldingTheClientsLock 15m 1 pass - -
run internal/bus - TestASeveredConnectionSendsNothingAPublishWaitedBehindAHeldWrite 15m 1 pass - -
run internal/bus - TestAStoredPublishKeepsItsBoundWhileAConnectionEventWaitsForAStalledWrite 15m 1 pass - -

exit "$failed"
