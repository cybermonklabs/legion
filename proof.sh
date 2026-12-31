#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined' | cut -c1-330 | head -${1:-80}; }
cd packages/daemon
echo "== vet"; go vet ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"; go vet -tags e2e ./internal/daemon ./internal/intake; echo "exit $?"
echo "== intake, race"; go test -race -vet=off -count=1 -timeout 2400s ./internal/intake 2>&1 | f
echo "== daemon"; go test -vet=off -count=1 -timeout 3000s ./internal/daemon 2>&1 | f 120
echo "== end"
