#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher; C="$P/sessionpath $P/sessionlist $P/api $P/natscallout $P/oauth $P/logindb ./listenerwire/... ./cmd/cipher-refgen"
step vet go -C $E vet $C ./cmd/cipherd ./internal/lint/...
step vet-hooks go -C $E vet -tags testhooks $C ./cmd/cipherd
step vet-multi go -C $E vet -tags multiprocess ./cmd/cipherd
step refusals bash -c 'cd packages/envoy && go run ./cmd/cipher-refgen --refusals ../.. | diff - cmd/cipher-refgen/testdata/refusals.json'
step install bun install --frozen-lockfile
step packages go -C $E test -count=1 -timeout 25m $C
step live go -C $E test -count=1 -timeout 25m -run 'LoginsDatabase|LoginsTables|SessionsPath|Path|NewLink|List' ./cmd/cipherd
step controls wipcheck/fence-controls/run.sh
exit $bad
