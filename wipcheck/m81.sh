#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher
step vet go -C $E vet ./cmd/... ./natsurl ./natscred ./natsgrant ./natslayout/... ./rolelease/... ./listenerwire/... ./internal/bus ./internal/ciphertoken ./internal/cipherclient ./internal/roleservice/... $P/... ./infra/core
step packages go -C $E test -count=1 -timeout 25m $P/natscallout $P/oauth $P/oauthwire $P/oauthstore $P/config $P/sessionpath $P/logindb $P/api ./natsgrant ./natscred ./internal/cipherclient ./internal/ciphertoken ./infra/core ./cmd/cipher-refgen
exit $bad
