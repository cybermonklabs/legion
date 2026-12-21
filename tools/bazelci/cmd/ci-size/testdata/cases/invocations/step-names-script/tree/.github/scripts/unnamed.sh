#!/bin/bash
set -euo pipefail
cd packages/web
bunx playwright test --config e2e/playwright.config.ts --project=unnamed
