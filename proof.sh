#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
W=$(mktemp -d); (cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
echo "== compile"; (cd packages/daemon && go vet ./internal/intake ./internal/admit ./internal/daemon 2>&1) | grep -vE '^#|downloading' | cut -c1-260 | head -30; echo "COMPILED ${PIPESTATUS[0]}"
v() { echo "== vet $1 $2"; (cd "$1" && go vet $2 ./... 2>&1) | grep -vE '^#|downloading' | cut -c1-240 | head -30; echo "exit ${PIPESTATUS[0]}"; }
v packages/daemon ""; v packages/daemon "-tags e2e"; v packages/envoy ""; v packages/envoy "-tags testhooks"; v packages/envoy/infra ""; v tools ""
r() { (cd "$1/packages/daemon" && go test -vet=off -count=1 -timeout 1500s $2 2>&1) | grep -v 'source caller=' | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300; }
echo "== H1 intake"; r . ./internal/intake | head -30
echo "== H1 admit"; r . ./internal/admit
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git eb09e9fcb03ef0167f241ac4391e6b8eb5827834 && mkdir -p $W/main && git archive eb09e9fcb03ef0167f241ac4391e6b8eb5827834 | tar -x -C $W/main || echo "no main tree"
echo "== main admit"; r $W/main ./internal/admit
echo "== H1 fault workflow record"; r . "./internal/fault ./internal/workflow" | head -30
echo "== end"
