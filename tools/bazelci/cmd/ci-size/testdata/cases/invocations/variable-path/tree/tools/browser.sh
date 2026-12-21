#!/bin/bash
cd packages/web
bunx playwright test --config e2e/playwright.config.ts --project=elsewhere
