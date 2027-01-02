set -x
/work/bin/rt-npm-cache bun install --frozen-lockfile | tail -3
(cd packages/contracts && bun run gen:api) | tail -5
unset DATABASE_URL
(cd packages/dispatch && bun run typecheck); echo "TYPECHECK exit $?"
(cd packages/dispatch && bunx biome check --diagnostic-level=warn --max-diagnostics=none .); echo "BIOME exit $?"
(cd packages/dispatch && bun run build:contracts && bun run build:web:test) | tail -2
(cd packages/dispatch && DISPATCH_E2E_STUB_ONLY=1 bun run e2e:stub --workers=6 --retries=0 --reporter=list); echo "STUB exit $?"
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
S="ask-body-today ask-card-rewrite-place block-references nav-column.e2e question-map-load subject-extent hover-preview text-references document-references"
(cd packages/dispatch && bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone --project=webkit --project=webkit-iphone --project=firefox --project=chromium-alone --workers=6 --retries=1 --reporter=list $S); echo "REAL exit $?"
(cd packages/dispatch && bun test --parallel=4 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline web 2>&1 | grep -vE "^\(pass\)" | tail -60); echo "WEB exit ${PIPESTATUS[0]}"
