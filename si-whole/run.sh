#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
step build go -C packages/envoy build ./...
step vet go -C packages/envoy vet ./cmd/cipherd ./internal/cipher/config
step config go -C packages/envoy test -count=1 ./internal/cipher/config
step start go -C packages/envoy test -count=1 -v -run '^TestTheStartRefuses' ./cmd/cipherd
step whole go -C packages/envoy test -count=1 -v -timeout 20m -run '^(TestTwoAuthProcessesKeep|TestAMovedSessionsProgram|TestAfterARestoreNoSession)' ./cmd/cipherd
exit $bad
