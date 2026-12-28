#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
E=packages/envoy; P=./internal/cipher
step vet go -C $E vet $P/... ./cmd/cipherd ./cmd/cipher-refgen ./internal/pgmigrate/... ./internal/lint/... ./internal/cipherclient ./natscred
step install bun install --frozen-lockfile
for d in packages/cipher-client packages/envoy-client packages/claude-envoy; do step "types-$(basename $d)" bash -c "cd $d && bun run typecheck"; done
step types-host bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/cipher-client packages/envoy-client scripts/e2e/session-path-host.ts
step bun-cipher bash -c "cd packages/cipher-client && bun test"
step bun-envoy bash -c "cd packages/envoy-client && bun run test"
step live go -C $E test -count=1 -timeout 20m -run 'List|CountOf|FailedRead|OneSlowRead|HangsUpDuringARead|TypeScriptHost' ./cmd/cipherd
step packages go -C $E test -count=1 -timeout 25m $P/... ./cmd/cipher-refgen ./internal/pgmigrate/... ./internal/bus ./internal/cipherclient ./internal/ciphertoken ./internal/lint/... ./natscred ./natsgrant ./listenerwire/...
step cipherd go -C $E test -count=1 -timeout 25m ./cmd/cipherd
exit $bad
