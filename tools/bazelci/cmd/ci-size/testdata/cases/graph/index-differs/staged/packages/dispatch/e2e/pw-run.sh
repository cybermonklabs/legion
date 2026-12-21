#!/bin/bash
cd "$(dirname "$0")/.." || exit 1
exec bunx playwright test --config e2e/playwright.config.ts --project=staged "$@"
