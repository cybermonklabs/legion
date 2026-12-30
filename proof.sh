#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
cd packages/daemon; echo "== vet"; go vet ./internal/intake ./internal/api ./internal/daemon ./cmd/legion 2>&1 | grep -vE '^#|downloading' | head -20; echo "exit ${PIPESTATUS[0]}"
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined' | cut -c1-300 | head -60; }
echo "== intake api legion"; go test -vet=off -count=1 -timeout 1500s ./internal/intake ./internal/api ./cmd/legion 2>&1 | f; echo "== end"
