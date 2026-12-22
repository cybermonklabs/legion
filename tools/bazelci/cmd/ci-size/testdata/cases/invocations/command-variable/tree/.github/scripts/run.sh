#!/bin/bash
set -euo pipefail
# The text sets the first command to a literal value; the second comes from outside it.
run='bunx playwright test --config e2e/playwright.config.ts --project=set'
bash -c "$run"
bash -c "$SUITE_COMMAND"
