#!/usr/bin/env bash
# the login pools' tests, the live tests of silent connections, and the faults of both
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy; go vet ./cmd/cipherd ./internal/cipher/logindb; echo "=== vet rc=$?"
F() { grep -E '^\s*--- |^(ok|FAIL)|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|panic|Error:|DATA RACE' | grep -v ': > ' | cut -c1-300 | head -90; }
go test -race -count=3 -v ./internal/cipher/logindb 2>&1 | F
go test -count=3 -v -run 'TestEachSilentConnection' ./cmd/cipherd 2>&1 | F
go test -count=1 -v -run 'TripForEachStatementToTheLogins|TestAFirstConnectionThatGoesSilent|TestAnOutageOf|HangsUpDuringARead|OneSlowRead|LoginsDatabaseIsAway' ./cmd/cipherd 2>&1 | F
cd ../..; packages/envoy/scripts/airlock-mutants.sh $(cat wipcheck/faults.txt)
