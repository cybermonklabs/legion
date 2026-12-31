#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
mkdir -p $W/b; (cd $W && GOFLAGS= GOBIN=$W/b go install github.com/nats-io/nats-server/v2@v2.10.29 2>&1 | tail -3); ls -la $W/b; export TESTNATS_SERVER_2_10_29=$W/b/nats-server TESTNATS_HUB_IMAGE_SERVER=$W/nats-server
cd packages/envoy
echo "== final change"; go test -vet=off -tags natslive -count=1 -timeout 2400s ./internal/bus/legacycap ./internal/cipher/natscallout 2>&1 | f 40
git worktree add -q $W/old HEAD~2; cd $W/old/packages/envoy
echo "== base"; go test -vet=off -tags natslive -count=1 -timeout 2400s ./internal/bus/legacycap ./internal/cipher/natscallout 2>&1 | f 40
echo "== end"
