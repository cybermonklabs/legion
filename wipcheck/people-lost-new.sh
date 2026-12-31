#!/usr/bin/env bash
# people-lost-new.sh: the change's own tests, verbose with their times
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
bad=0
run() { p=$1 k=$2; shift 2; go test -tags testhooks -count=1 -timeout 25m -v -run "$k" "$@" "$p" 2>&1 | grep -E '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|\.go:[0-9]+:' | grep -v 'cloned from' | cut -c1-900 | head -${LINES_MAX:-400}; rc=${PIPESTATUS[0]}; echo "=== $p rc=$rc"; [ "$rc" = 0 ] || bad=1; }
run ./internal/ciphertoken 'Omi|LostItsProject|Principal|Project'
run ./internal/dispatch/access 'CredentialCovers|TheListRule|Resolve|Visib'
run ./internal/dispatch/api/tests/access 'ALostProject|NeverNamedAProject|ThatItsTokenLost|ALostProjectIsNot|LostItsWholeList|AfterALoss|LostItsProjectAsBefore|NotToALostOne|LostItsLastProject' ${RACE:+-race}
run ./internal/dispatch/api/tests/checks 'TestCapabilityKeepsAnOwedHiddenCheckUnreadable'
run ./cmd/listener 'TestTheHandoverGateHandsOverOnly'
exit $bad
