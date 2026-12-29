#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
step install bun install --frozen-lockfile
for d in packages/cipher-client packages/envoy-client packages/claude-envoy packages/pi-envoy; do step "types-$(basename $d)" bash -c "cd $d && bun run typecheck"; done
step types-host bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/envoy-client/src packages/cipher-client/src scripts/e2e/session-path-host.ts
step bun-cipher bash -c "cd packages/cipher-client && bun test"
step bun-envoy bash -c "cd packages/envoy-client && bun run test"
step bun-claude bash -c "cd packages/claude-envoy && bun test tests/channel-nats.test.ts tests/envoy-client.test.ts"
step fault packages/envoy/scripts/airlock-mutants.sh nats-session-path-successor-of-a-person-alone nats-session-path-successor-by-the-names-holder
exit $bad
