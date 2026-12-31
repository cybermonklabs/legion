#!/usr/bin/env bash
# people-final-own.sh: vet of the packages the change touches, then the change's own tests, verbose with their times
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
bad=0
go vet -tags testhooks ./internal/ciphertoken ./internal/cipher/oauthwire ./internal/dispatch/access ./internal/dispatch/store ./internal/dispatch/api/core ./internal/dispatch/api/tests/access ./internal/dispatch/api/tests/checks ./cmd/dispatch ./cmd/listener 2>&1; rc=$?; echo "=== vet rc=$rc"; [ "$rc" = 0 ] || bad=1
run() { p=$1 k=$2; shift 2; go test -tags testhooks -count=1 -timeout 25m -v -run "$k" "$@" "$p" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-900 | head -${LINES_MAX:-400}; rc=${PIPESTATUS[0]}; echo "=== $p rc=$rc"; [ "$rc" = 0 ] || bad=1; }
run ./internal/ciphertoken 'Lost|Loss|Principal|Project'
run ./internal/dispatch/access 'CredentialCovers|TheListRule|Resolve|Visib|Alike'
run ./internal/dispatch/store 'SessionUse|UsedTheSession|FirstUse|ASessionsRow|TieAndAPlacing|SourceMoves|SearchRecord|SearchingSession'
run ./internal/dispatch/api/tests/access 'ALostProject|NeverNamedAProject|ThatItsTokenLost|LostItsWholeList|AfterALoss|WithoutALoss|LostItsProject|NotToALostOne|LostItsLastProject|ClosesOnce|ResultRoutesSecondChecks|ReadsUnderTheLocks|GivesItsSessionItsProject|SessionUse|ThatOnlyNamesASession' ${RACE:+-race}
run ./internal/dispatch/api/tests/checks 'TestCapabilityKeepsAnOwedHiddenCheckUnreadable|Pin'
run ./cmd/dispatch 'TestDispatchNeverAsksTheBrokerForTheEffectiveProjects'
run ./cmd/listener 'TestTheHandoverGateHandsOverOnly|Relay.*Socket'
exit $bad
