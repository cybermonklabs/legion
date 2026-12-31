#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
cd packages/envoy
echo "== listener hooks"; go test -vet=off -tags testhooks -count=1 -timeout 5000s ./cmd/listener > $W/out 2>&1; echo "exit $?"
grep -aE '^--- FAIL|^(ok|FAIL|panic)' $W/out
echo "== reasons"; grep -aE '_test\.go:[0-9]+: ' $W/out | grep -aE 'DUCKDB|TELEMETRY_' | sed -E 's/.*_test\.go:[0-9]+: //' | cut -c1-60 | sort | uniq -c
echo "== end"
