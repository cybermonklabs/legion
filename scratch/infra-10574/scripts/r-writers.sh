set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run typecheck; echo "TYPECHECK exit $?"
bun run build:contracts | tail -2; bun run build:web:test | tail -2
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=6 --retries=0 --reporter=list --output /work/out/new web-writers.e2e issue-threads-tab.e2e; echo "NEW exit $?"
git show HEAD^:packages/dispatch/e2e/web-writers.e2e.ts > e2e/web-writers.e2e.ts
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=6 --retries=0 --reporter=list --output /work/out/old web-writers.e2e; echo "OLD exit $?"
