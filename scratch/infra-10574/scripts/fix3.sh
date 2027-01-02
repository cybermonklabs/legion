set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run typecheck; echo "TYPECHECK exit $?"
bun run build:contracts | tail -2; bun run build:web:test | tail -2
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=3 --repeat-each=5 --retries=0 --reporter=list --output /work/out/focus issue-page-i.e2e -g "a read that drops the focused row"; echo "FOCUS exit $?"
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --workers=6 --retries=1 --reporter=list --output /work/out/reach issue-page-i.e2e ask-card-quote.e2e refresh-freshness.e2e reference-status.e2e reference-copy.e2e block-references.e2e doc-links.e2e live-socket.e2e; echo "REACH exit $?"
