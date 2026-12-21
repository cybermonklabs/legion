#!/bin/sh
bunx playwright test --config e2e/playwright.config.ts --project=a
bunx playwright test --config e2e/playwright.config.ts --project=b
