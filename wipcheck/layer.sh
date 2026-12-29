#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher
step vet go -C $E vet $P/... ./cmd/cipherd ./cmd/cipher-refgen ./internal/pgmigrate/... ./internal/lint/...
step live go -C $E test -count=1 -timeout 20m -run 'CountOf|FailedRead|OneSlowRead|HangsUpDuringARead' ./cmd/cipherd
step faults $E/scripts/airlock-mutants.sh $(cd $E && git ls-files '*nats-callout-reads-*.patch' | xargs -n1 basename -s .patch)
step packages go -C $E test -count=1 -timeout 25m $P/... ./cmd/cipher-refgen ./internal/pgmigrate/... ./internal/bus ./internal/cipherclient ./internal/ciphertoken ./internal/lint/... ./natscred ./natsgrant ./listenerwire/...
step cipherd go -C $E test -count=1 -timeout 25m ./cmd/cipherd
exit $bad
