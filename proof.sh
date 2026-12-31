#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
cd packages/envoy/infra
echo "== vet infra"; go vet ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"
echo "== infra tests"; go test -vet=off -count=1 -timeout 3000s ./... 2>&1 | f
cd $R/packages/daemon
echo "== vet daemon"; go vet ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"
echo "== intake"; go test -vet=off -count=1 -timeout 2400s ./internal/intake 2>&1 | f
echo "== end"
