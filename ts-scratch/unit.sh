#!/usr/bin/env bash
cd "$(git rev-parse --show-toplevel)"
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; echo "=== $name rc=$?"; }
step envoy-client bash -c "cd packages/envoy-client && bun test --timeout 45000 src/__tests__/nats-credential-keeper.test.ts src/__tests__/nats-credential-deadlines.test.ts src/__tests__/nats-credential.test.ts src/__tests__/nats-peer-echo.test.ts src/__tests__/nats-switch-unregistered.test.ts src/__tests__/nats-redial.test.ts src/__tests__/nats-dial-retry.test.ts src/__tests__/nats-auth.test.ts src/__tests__/broker-credential.test.ts src/token-file-credential.test.ts"
step claude-envoy bash -c "cd packages/claude-envoy && bun test --timeout 45000 tests/channel-nats.test.ts"
step types-envoy bash -c "cd packages/envoy-client && bun run typecheck"
step types-cipher bash -c "cd packages/cipher-client && bun run typecheck"
step types-host bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step biome bunx biome check --diagnostic-level=warn packages/envoy-client/src/__tests__/nats-credential-keeper.test.ts packages/envoy-client/src/__tests__/nats-peer-echo.test.ts packages/envoy-client/src/broker-credential.ts packages/envoy-client/src/nats-credential.ts scripts/e2e/session-path-host.ts 
step gofmt gofmt -l packages/envoy/cmd/cipherd
step knip bunx knip --no-progress
