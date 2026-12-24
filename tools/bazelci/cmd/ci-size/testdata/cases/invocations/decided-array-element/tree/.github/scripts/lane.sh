#!/bin/bash
set -euo pipefail
projects=(--project=chromium --project=iphone)
if [ "${1:-}" = full ]; then
  projects[1]=--project=webkit
  projects[2]=--project=firefox
fi
bunx playwright test --config e2e/playwright.config.ts "${projects[@]}"
