#!/usr/bin/env bash
# the held-back commit: its packages, its live tests three times, its faults
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
F() { grep -E '^\s*--- |^(ok|FAIL)|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|panic|Error:|DATA RACE|refused sign-ins' | grep -v ': > ' | cut -c1-320 | head -${1:-120}; }
cd packages/envoy; go vet ./cmd/cipherd ./internal/cipher/logindb ./internal/cipher/natshold ./internal/cipher/sessionpath; echo "=== vet rc=$?"
go test -race -count=3 ./internal/cipher/logindb ./internal/cipher/natshold ./internal/cipher/sessionpath 2>&1 | F 40; echo "=== packages done"
go test -count=2 -timeout 25m -v -run 'Silent|PoolsOf|TripForEachStatement|CountOf|FailedRead|BadRow|HangsUp|OneSlowRead|LoginsDatabase|LoginsTables|DoesNotAnswer|AWordOfItsOwn' ./cmd/cipherd 2>&1 | grep -E '^--- |^    --- FAIL|^(ok|FAIL)|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | cut -c1-320 | head -150; echo "=== live done"
go test -count=1 -timeout 25m -run 'SessionsPath|SessionPath|Path' ./cmd/cipherd 2>&1 | F 60; echo "=== paths done"
cd ../..; packages/envoy/scripts/airlock-mutants.sh $(cat wipcheck/faults.txt)
