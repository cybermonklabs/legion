#!/bin/bash
# A workflow value may hold `${{` where this script checks it.
cd packages/web
bunx playwright test --config e2e/playwright.config.ts
# ... and its end `}}` on a later line.
