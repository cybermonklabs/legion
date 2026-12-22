#!/bin/bash
set -euo pipefail
bunx playwright test --config e2e/playwright.config.ts --project="$(cat e2e/projects.txt)"
