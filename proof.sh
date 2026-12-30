#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; cd packages/daemon
echo "== vet daemon package"; go vet ./internal/daemon 2>&1 | grep -vE '^#|downloading' | cut -c1-260 | head; echo "COMPILED ${PIPESTATUS[0]}"
v() { echo "== vet $1 $2"; go vet $1 $2 2>&1 | grep -vE '^#|downloading' | cut -c1-260 | head -20; echo "exit ${PIPESTATUS[0]}"; }
v "" "./..."; v "-tags e2e" "./..."
W=$(mktemp -d); go build -o $W/nats-server github.com/nats-io/nats-server/v2; export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd ../envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-280 | head -60; }
echo "== the touched rows"; go test -vet=off -count=1 -timeout 1200s ./internal/daemon -run '^(TestDaemonPermissionsOnRealServers|TestNoDaemonHearsAReportOfAFailedRoleMessage|TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken|TestEveryConnectionOfAFreshDaemonDialsAsItsOwn|TestEachFreshGenerationsConnectionIsWatchedForItsReconnect)$' 2>&1 | f
echo "== intake natsauth"; go test -vet=off -count=1 -timeout 1200s ./internal/intake ./internal/natsauth 2>&1 | f; echo "== end"
