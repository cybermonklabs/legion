#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
cd packages/envoy
P="./internal/bus/... ./natsgrant/... ./natslevel/... ./natslayout/... ./internal/cipher/natscallout/... ./internal/cipher/wake ./internal/contracts ./eventline/... ./internal/store ./testnatsstream ./envoybus/... ./staticcensus/... ./natscensus/... ./githubrateevents ./topology/... ./consumernames/..."
echo "== vet"; go vet ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"
echo "== vet testhooks"; go vet -tags testhooks ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"
echo "== tests"; go test -vet=off -count=1 -timeout 2400s $P 2>&1 | f
echo "== tests testhooks"; go test -vet=off -tags testhooks -count=1 -timeout 2400s $P 2>&1 | f
echo "== end"
