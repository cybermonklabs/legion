set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
cd packages/dispatch
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
bun run build:contracts | tail -2; bun run build:web:test | tail -2
S="ask-card-rewrite-place issue-threads-first-thread refresh-freshness artifacts-refs-load ask-body-today block-references conversation-large conversation-page-boundary conversation-refresh-retention conversation-tree-acts conversation-tree-item-query conversation.e2e inbox-ask-card inbox-compose inbox-layout-widths inbox-thread-pane issue-dashboard-today issue-page-i issue-page-threads issue-threads-letters issue-threads-tab live-socket margin.e2e nav-column.e2e nested-directive phone-landing question-map-load spec-suggestion-decoration spec-suggestion-margin subject-extent tester-held-compose-reveal-probe tester-late-cross-issue-probe threads-large doc-links heavy-bodies"
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --project=webkit --project=webkit-iphone --project=firefox --workers=6 --retries=1 --reporter=list --output /work/out/real $S; echo "REAL exit $?"
bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 --retries=0 --reporter=list --output /work/out/alone $S; echo "ALONE exit $?"
