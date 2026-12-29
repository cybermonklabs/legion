#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher
step vet go -C $E vet $P/... ./cmd/cipherd ./cmd/cipher-refgen ./natscred ./internal/bus ./internal/cipherclient ./internal/ciphertoken ./internal/lint/... ./infra/core
step packages go -C $E test -count=1 -timeout 25m $P/... ./cmd/cipher-refgen ./internal/bus ./internal/cipherclient ./internal/ciphertoken ./internal/lint/... ./natscred ./natsgrant ./internal/pgmigrate/... ./listenerwire/...
step install bun install --frozen-lockfile
step cipherd go -C $E test -count=1 -timeout 25m ./cmd/cipherd
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none $(git diff --name-only --diff-filter=AM HEAD~1 -- '*.ts' '*.json' '*.jsonc')
for d in packages/cipher-client packages/envoy-client; do step "types-$(basename $d)" bash -c "cd $d && bun run typecheck"; done
step types-host bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step bun-cipher bash -c "cd packages/cipher-client && bun test"
step bun-envoy bash -c "cd packages/envoy-client && bun test"
step bun-claude bash -c "cd packages/claude-envoy && bun test tests/channel-nats.test.ts && bun run typecheck"
exit $bad
