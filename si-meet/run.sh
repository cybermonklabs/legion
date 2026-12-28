#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
P=./internal/cipher
step vet go -C packages/envoy vet $P/... ./cmd/cipherd ./cmd/cipher-refgen ./natscred ./internal/bus ./internal/cipherclient ./internal/ciphertoken
step refusals bash -c 'go -C packages/envoy run ./cmd/cipher-refgen --refusals ../.. | diff packages/envoy/cmd/cipher-refgen/testdata/refusals.json -'
step small go -C packages/envoy test -count=1 $P/config $P/sessionpath $P/oauthwire $P/natscallout $P/hold $P/identity/... ./cmd/cipher-refgen ./internal/cipherclient ./natscred ./natsgrant ./listenerwire/native
step api go -C packages/envoy test -count=1 -timeout 30m $P/api
step cipherd go -C packages/envoy test -count=1 -timeout 60m ./cmd/cipherd
exit $bad
