set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
(cd packages/dispatch && bun run typecheck); echo "TYPECHECK exit $?"
