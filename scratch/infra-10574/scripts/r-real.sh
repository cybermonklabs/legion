set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run build:contracts | tail -2; bun run build:web:test | tail -2
S="ask-card-quote.e2e refresh-freshness.e2e reference-copy.e2e block-references.e2e doc-links.e2e spec-suggestion-decoration.e2e inbox-compose.e2e deep-links.e2e issue-page-dashboard.e2e issue-page-h.e2e issue-page-i.e2e issue-page-j.e2e issue-page-l.e2e issue-page-line-acts.e2e issue-page-m.e2e issue-page-threads.e2e issue-dashboard-today.e2e issue-page-n-waiting.e2e load-settled.e2e live-socket.e2e conversation-large.e2e threads-large.e2e artifacts-refs-load.e2e margin.e2e reference-status.e2e"
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --project=webkit --project=webkit-iphone --project=firefox --workers=6 --retries=1 --reporter=list --output /work/out/real $S; echo "REAL exit $?"
bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 --retries=0 --reporter=list --output /work/out/alone $S; echo "ALONE exit $?"
