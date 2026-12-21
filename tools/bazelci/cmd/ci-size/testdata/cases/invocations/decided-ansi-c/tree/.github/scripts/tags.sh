#!/bin/bash
set -euo pipefail
# The lane's tags, one a line; Playwright's --grep takes them as one alternation.
tags="@pr
@smoke"
bunx playwright test --config e2e/playwright.config.ts --grep="${tags//$'\n'/|}"
bunx playwright test --config e2e/playwright.config.ts --grep=$'\x40visual'
