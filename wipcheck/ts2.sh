#!/usr/bin/env bash
unset NO_PROXY no_proxy
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
step install bun install --frozen-lockfile
for d in packages/cipher-client packages/envoy-client packages/claude-envoy packages/pi-envoy packages/dispatch packages/test-fixtures; do grep -q '"typecheck"' $d/package.json && step "types-$(basename $d)" bash -c "cd $d && bun run typecheck"; done
step types-host bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none $(cat wipcheck/final-ts.txt)
step knip bunx knip
step bun-cipher bash -c "cd packages/cipher-client && bun run test"
step bun-envoy bash -c "cd packages/envoy-client && bun run test"
step bun-claude bash -c "cd packages/claude-envoy && bun test tests/channel-nats.test.ts tests/envoy-client.test.ts tests/codex-shared-server.test.ts"
exit $bad
