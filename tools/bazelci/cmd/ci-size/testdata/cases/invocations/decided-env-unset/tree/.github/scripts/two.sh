#!/bin/bash
set -euo pipefail
export DISPATCH_E2E_STALL=/tmp/stall
env -u DISPATCH_E2E_STALL DISPATCH_E2E_B=1 bunx playwright test --config e2e/playwright.config.ts --project=two
bunx playwright test --config e2e/playwright.config.ts --project=one
