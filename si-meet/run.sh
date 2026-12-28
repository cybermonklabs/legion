#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
P=./internal/cipher
step whole go -C packages/envoy test -count=1 -v -timeout 20m -run '^(TestTwoAuthProcessesKeep|TestAMovedSessionsProgram|TestAfterARestoreNoSession)' ./cmd/cipherd
step hub go -C packages/envoy test -count=1 -timeout 20m $P/natscallout $P/config ./internal/cipherclient
exit $bad
