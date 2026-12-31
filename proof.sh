#!/usr/bin/env bash
sed -n '1,7p' /dev/null
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
cd packages/daemon
echo "== daemon at HEAD"; go test -vet=off -count=1 -timeout 3000s ./internal/daemon 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined' | cut -c1-330 | head -120
echo "== end"
