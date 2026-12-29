#!/usr/bin/env bash
bad=0; step() { local name=$1; shift; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc"; [ $rc = 0 ] || bad=1; }
step install bun install --frozen-lockfile
for d in packages/cipher-client packages/envoy-client; do step "types-$(basename $d)" bash -c "cd $d && bun run typecheck"; done
step keeper bash -c "cd packages/envoy-client && bun test src/__tests__/nats-credential-keeper.test.ts src/__tests__/nats-redial.test.ts"
step biome bunx biome check --diagnostic-level=warn --max-diagnostics=none $(cat wipcheck/si-ts.txt)
exit $bad
