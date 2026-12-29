#!/usr/bin/env bash
# what the second merge of main touches: the Go client's dial, and what builds on it
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; E=packages/envoy
step() { local n=$1; shift; "$@" 2>&1 | grep -E '^(ok|FAIL|---)|--- FAIL|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | cut -c1-300 | tail -40; echo "=== $n rc=${PIPESTATUS[0]}"; }
step vet go -C $E vet ./cmd/cipherd ./internal/bus ./natsconn ./natscred ./internal/cipher/...
step client go -C $E test -count=1 -timeout 20m ./internal/bus ./natsconn ./natscred ./natsurl
step login go -C $E test -count=2 ./internal/cipher/logindb
step live go -C $E test -count=1 -timeout 25m -run 'SessionsPath|SessionPath|HeldToItsProjects|Silent|Program' ./cmd/cipherd
packages/envoy/scripts/airlock-mutants.sh $(cat wipcheck/last2-faults.txt)
