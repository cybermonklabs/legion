#!/usr/bin/env bash
# both clients, the plugins and the test host on nats.js v3, after a clean install
unset NO_PROXY no_proxy
bad=0; step() { local name=$1; shift; echo "=== $name starts"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
step install bun install --frozen-lockfile
for f in lib/protocol.js lib/esm/protocol.js; do echo "hook in $f: $(cat node_modules/.bun/@nats-io+nats-core@3.5.0*/node_modules/@nats-io/nats-core/$f | grep -c 'dialFailed?.(')"; done
for d in cipher-client envoy-client claude-envoy pi-envoy test-fixtures; do step "types-$d" bash -c "cd packages/$d && bun run typecheck"; done
step types-host bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none $(cat wipcheck/v3-ts.txt)
step knip bunx knip
step bun-cipher bash -c "cd packages/cipher-client && bun run test"
step bun-envoy bash -c "cd packages/envoy-client && bun run test"
step bun-wss bash -c "cd packages/envoy-client && PATH=\$PATH bun test --timeout 60000 ./test/nats-wss.integration.ts"
step bun-claude bash -c "cd packages/claude-envoy && bun test tests/channel-nats.test.ts tests/envoy-client.test.ts tests/codex-shared-server.test.ts"
step bun-pi bash -c "cd packages/pi-envoy && bun test extensions/nats-broker-trade.test.ts extensions/nats-start.test.ts"
exit $bad
