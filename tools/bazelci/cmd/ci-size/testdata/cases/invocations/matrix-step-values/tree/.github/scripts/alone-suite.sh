#!/usr/bin/env bash
# One unsharded project, one row at a time: <project> is the leg's Playwright project, the alone
# job's matrix value, and <connections> the stack's connection limit.
set -euo pipefail

[ "$#" -eq 2 ] || exit 2
project=$1
connections=$2
export DISPATCH_E2E_PG_CONNECTIONS=$connections
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers=1
