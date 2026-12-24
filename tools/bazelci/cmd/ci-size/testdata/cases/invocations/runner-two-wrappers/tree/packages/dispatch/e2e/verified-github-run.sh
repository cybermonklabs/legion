#!/usr/bin/env bash
# //packages/dispatch:e2e_verified_github's rows: UI and ACCOUNT in one Playwright run, then CACHE
# with DISPATCH_E2E_GITHUB_EVENTS=1, from packages/dispatch, after
# .github/scripts/dispatch-browser-built-inputs.sh has exported the built programs.
set -euo pipefail

: "${PGBIN:?the postgresql_server tool sets PGBIN}"
export DISPATCH_E2E_PG_BIN=$PGBIN
export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  e2e/github-line-snippets.e2e.ts e2e/github-account-link.multiprocess.e2e.ts
DISPATCH_E2E_GITHUB_EVENTS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  e2e/github-snippet-cache.multiprocess.e2e.ts
