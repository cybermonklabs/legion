#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher
step vet go -C $E vet $P/... ./cmd/cipherd ./cmd/cipher-refgen ./natscred ./internal/bus ./internal/cipherclient ./internal/ciphertoken ./infra/core
step packages go -C $E test -count=1 -timeout 25m $P/... ./cmd/cipher-refgen ./internal/cipherclient ./internal/ciphertoken ./natscred ./natsgrant ./listenerwire/...
step cipherd go -C $E test -count=1 -timeout 25m ./cmd/cipherd
exit $bad
