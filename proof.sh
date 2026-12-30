#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
v() { echo "== vet $1 $2 $3"; (cd "$1" && go vet $2 $3 2>&1) | grep -vE '^#|downloading' | cut -c1-240 | head -20; echo "exit ${PIPESTATUS[0]}"; }
v packages/envoy "" "./..."; v packages/envoy "-tags testhooks" "./cmd/dispatch ./cmd/listener ./internal/cipher/..."; v packages/envoy "-tags e2e" "./cmd/dispatch"; v packages/envoy/infra "" "./census/... ./cmd/..."; v packages/daemon "" "./internal/daemon ./internal/credential ./cmd/..."
echo "== tests"; (cd packages/envoy && go test -vet=off -count=1 -timeout 900s ./cipheraddr ./cipherclient ./internal/cipherclient 2>&1; go test -vet=off -count=1 -timeout 900s ./cmd/dispatch -run 'AgentSecretsURL|ProxiedLocalhost|TestDispatchIsBackAtOnce|BootConfig' 2>&1) | grep -aE '^(ok|FAIL|---|\s+---)|_test.go:[0-9]+:' | cut -c1-220 | head -30; echo "== end"
