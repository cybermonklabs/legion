#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
v() { echo "== vet $1 $2 $3"; (cd "$1" && go vet $2 $3 2>&1) | grep -vE '^#|downloading' | cut -c1-260 | head -30; echo "exit ${PIPESTATUS[0]}"; }
v packages/daemon "" "./..."; v packages/daemon "-tags e2e" "./..."; v packages/envoy "" "./..."; v packages/envoy "-tags testhooks" "./..."; v packages/envoy/infra "" "./..."
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |^\s+want|cannot use|undefined' | cut -c1-420 | head -90; }
echo "== intake"; (cd packages/daemon && go test -vet=off -count=1 -timeout 1500s ./internal/intake 2>&1) | f
echo "== envoy"; (cd packages/envoy && go test -vet=off -count=1 -timeout 1200s ./natsgrant ./consumernames ./internal/cipher/natscallout 2>&1) | f; (cd packages/envoy/infra && go test -vet=off -count=1 -timeout 1200s ./core ./gcp 2>&1) | f
echo "== daemon logins"; (cd packages/daemon && go test -vet=off -count=1 -timeout 1200s ./internal/daemon -run '^(TestDaemonPermissionsOnRealServers|TestEveryConnectionOfAFreshDaemonDialsAsItsOwn|TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken|TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect)$' 2>&1) | f; echo "== end"
