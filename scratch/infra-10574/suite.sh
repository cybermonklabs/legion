set -x
READS=$1
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
both() {
  (cd packages/contracts && bun run gen:api && bun run build:dispatch) | tail -3
  (cd packages/dispatch && bun run typecheck); echo "TYPECHECK $1 exit $?"
  (cd packages/dispatch && bun test --timeout 60000 e2e/fake/issues.test.ts e2e/fake/server.test.ts e2e/fake/answer-rules.test.ts e2e/stub scripts); echo "E2EUNIT $1 exit $?"
  (cd packages/dispatch && bun run test); echo "WEB $1 exit $?"
}
both whole-list
(cd packages/dispatch && bunx biome check --diagnostic-level=warn --max-diagnostics=none .); echo "BIOME exit $?"
(cd packages/contracts && bun run typecheck); echo "CONTRACTS exit $?"
git checkout -q "$READS"; git log -1 --format=%H
both reads
