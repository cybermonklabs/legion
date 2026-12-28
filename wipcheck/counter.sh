#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
step vet go -C packages/envoy vet ./cmd/cipherd ./internal/cipher/natscallout ./internal/cipher/oauth
step unit go -C packages/envoy test -count=1 -run 'Read|HoldView|HoldRow|Label|UnreadKey|Introspect|Unsigned|Malformed|StoredPath' ./internal/cipher/natscallout ./internal/cipher/oauth
step live go -C packages/envoy test -count=1 -timeout 20m -run 'CountOf|FailedRead|OneSlowRead|HangsUpDuringARead|LoginsDatabase|LoginsTables|ACopyWithoutItsHub|LoginsOwnList' ./cmd/cipherd
step faults packages/envoy/scripts/airlock-mutants.sh $(cd packages/envoy && git ls-files '*nats-callout-reads-*.patch' | xargs -n1 basename -s .patch)
exit $bad
