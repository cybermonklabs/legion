set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
unset DATABASE_URL
(cd packages/dispatch && bun run typecheck); echo "TYPECHECK exit $?"
(cd packages/dispatch && bunx biome check --diagnostic-level=warn --max-diagnostics=none .); echo "BIOME exit $?"
(cd packages/dispatch && bun run build:contracts && bun run build:web:test) | tail -2
(cd packages/dispatch && bun test --parallel=4 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline web > /tmp/web.log 2>&1; c=$?; grep -vE "^\(pass\)" /tmp/web.log | tail -80; echo "WEB exit $c")
