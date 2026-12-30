#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
echo "== vet daemon"; (cd packages/daemon && go vet ./internal/daemon ./internal/intake ./internal/admit ./internal/natsauth ./internal/workflow ./cmd/... 2>&1) | grep -v downloading | tail -20 | cut -c1-240
echo "== vet envoy"; (cd packages/envoy && go vet ./natsgrant ./consumernames ./internal/cipher/natscallout ./testnatscallout ./cmd/dispatch 2>&1) | grep -v downloading | tail -20 | cut -c1-240
echo "== tests"; (cd packages/daemon && W=$(mktemp -d) && go build -o $W/nats-server github.com/nats-io/nats-server/v2 && export TESTNATS_SERVER_2_15_4=$W/nats-server && go test -vet=off -count=1 -timeout 1500s ./internal/intake ./internal/workflow ./internal/natsauth 2>&1) | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+:' | cut -c1-260 | head -60; echo "== end"
