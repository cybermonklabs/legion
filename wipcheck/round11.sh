#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher
step vet go -C $E vet ./cmd/cipherd ./natsurl ./natscred ./internal/bus $P/... ./internal/lint/...
step vet-multi go -C $E vet -tags multiprocess ./cmd/cipherd
step install bun install --frozen-lockfile
step live go -C $E test -count=1 -timeout 25m -run 'CountOf|FailedRead|BadRow|OneSlowRead|HangsUpDuringARead|Silent|PoolsOf|DispatchThatDoesNot|HeldToItsProjects|AWordOfItsOwn|List|LoginsDatabase|LoginsTables|SessionsPath|Path' ./cmd/cipherd
step packages go -C $E test -count=1 -timeout 25m ./natsurl ./natscred ./consumernames ./internal/holdrecord/... ./internal/testnats/... ./internal/bus $P/... ./cmd/cipher-refgen
step again go -C $E test -count=3 -timeout 25m -run 'Silent|PoolsOf|TripForEachStatement|CountOf|AWordOfItsOwn|List' ./cmd/cipherd
step race go -C $E test -race -count=3 ./internal/cipher/logindb ./internal/cipher/natshold ./internal/cipher/sessionlist
exit $bad
