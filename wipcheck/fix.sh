#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
R=$PWD; E=packages/envoy; P=./internal/cipher
step fixed go -C $E test -count=1 -timeout 25m $P/oauth $P/oauthstore $P/oauthwire $P/natscallout
step faults bash $E/scripts/airlock-mutants.sh nats-session-path-registration-of-the-whole-pod nats-session-path-registration-of-the-whole-machine nats-session-path-too-old-with-wider-rights nats-session-path-too-old-with-todays-rights
step install bun install --frozen-lockfile
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/cipher-client packages/envoy-client scripts/e2e/session-path-host.ts knip.jsonc
for d in packages/cipher-client packages/envoy-client scripts; do step "types-$(basename $d)" bash -c "cd $d && bun run typecheck"; done
step bun-cipher bash -c "cd packages/cipher-client && bun test"
step bun-envoy bash -c "cd packages/envoy-client && bun test src/__tests__/nats-credential-keeper.test.ts src/__tests__/nats-dial-retry.test.ts"
step knip bunx knip --no-progress
exit $bad
