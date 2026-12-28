#!/usr/bin/env bash
# The TypeScript host against this tree's auth service, and against one that judges a login by the stored path alone.
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0
step() { local name=$1 want=$2; shift 2; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc want=$want"; [ $rc = "$want" ] || bad=1; }
step install 0 /work/bin/rt-npm-cache bun install --frozen-lockfile
step gen-api 0 bun packages/contracts/scripts/gen-api.ts
step biome 0 bunx biome check --diagnostic-level=warn --max-diagnostics=none scripts/e2e/session-path-host.ts packages/cipher-client packages/envoy-client/src/nats-credential.ts packages/envoy-client/src/nats-connection.ts
step typecheck 0 bun x --no-install tsgo --noEmit -p scripts/e2e/lib
host() { go -C packages/envoy test -count=1 -v -timeout 10m -run '^TestATypeScriptHostComesBackOnItsSessionsPathByItself$' ./cmd/cipherd; }
step host 0 host
git apply packages/envoy/internal/cipher/sessionpath/testdata/mutants/nats-session-path-judged-by-the-row-alone.patch || exit 9
step host-row-alone 1 host
exit $bad
