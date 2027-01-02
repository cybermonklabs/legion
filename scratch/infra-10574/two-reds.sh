set -x
OLD=$RT_SECOND_ROOT; NEW=$(pwd)
stub() {
  cd "$1"
  /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2
  (cd packages/contracts && bun run gen:api) | tail -2
  (cd packages/dispatch && bun run build:contracts && bun run build:web:test) | tail -2
  (cd packages/dispatch && DISPATCH_E2E_STUB_ONLY=1 bun run e2e:stub --workers=6 --retries=0 --repeat-each=25 --reporter=list -g "entry chunk is missing once reloads"); echo "STUBROW $2 exit $?"
}
unset DATABASE_URL
stub "$NEW" head
stub "$OLD" main
cd "$NEW/packages/dispatch"
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --repeat-each=4 --reporter=list --output /work/out/717 -g "first line stands above the question on every surface" ask-body-today; echo "ROW717 exit $?"
