#!/usr/bin/env bash
# runs the dead-connection test five times and its planted fault once
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy; go vet ./cmd/cipherd; echo "=== vet rc=$?"
F() { grep -E '^\s*--- |^(ok|FAIL)|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|panic|Error:' | grep -v ': > ' | cut -c1-300 | head -60; }
go test -count=5 -v -run 'TestEachSilentConnection' ./cmd/cipherd 2>&1 | F
go test -count=1 -v -run 'TripForEachStatementToTheLogins|TestAFirstConnectionThatGoesSilent|HangsUpDuringARead|OneSlowRead' ./cmd/cipherd 2>&1 | F
cd ../..; packages/envoy/scripts/airlock-mutants.sh nats-session-path-login-pool-lends-a-silent-connection-again
