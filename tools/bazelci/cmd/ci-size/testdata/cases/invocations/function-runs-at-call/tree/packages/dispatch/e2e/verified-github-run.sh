#!/usr/bin/env bash
# The verified GitHub rows: UI and ACCOUNT in one Playwright run, then CACHE in a second with
# DISPATCH_E2E_GITHUB_EVENTS=1. Each run lists its rows with --list first. never is declared and not
# called, so no call gives its run arguments.
set -euo pipefail

output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_verified_github}

run() {
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 "$@"
}

never() {
  bunx playwright test --config e2e/playwright.config.ts --project=chromium "$@"
}

ui=(e2e/github-line-snippets.e2e.ts e2e/github-account-link.multiprocess.e2e.ts)
cache=(e2e/github-snippet-cache.multiprocess.e2e.ts)

export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
run --list "${ui[@]}"
run --output "$output/ui" "${ui[@]}"
DISPATCH_E2E_GITHUB_EVENTS=1 run --list "${cache[@]}"
DISPATCH_E2E_GITHUB_EVENTS=1 run --output "$output/cache" "${cache[@]}"
