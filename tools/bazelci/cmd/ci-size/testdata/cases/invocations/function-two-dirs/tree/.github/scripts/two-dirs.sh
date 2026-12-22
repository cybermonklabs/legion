#!/usr/bin/env bash
# One function, called with the same arguments from two package directories: each call is a run of
# its own directory's suite.
set -euo pipefail

run() {
  bunx playwright test --config e2e/playwright.config.ts --project=chromium "$@"
}

cd packages/a
run e2e/a.e2e.ts
cd ../b
run e2e/a.e2e.ts
