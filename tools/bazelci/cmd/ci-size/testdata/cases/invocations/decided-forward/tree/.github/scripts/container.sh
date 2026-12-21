#!/bin/bash
set -euo pipefail
project=$1
target="e2e_${project//-/_}"
forward=""
for name in CI PLAYWRIGHT_BASE_URL; do
  forward="$forward -e $name"
done
docker run --rm $forward -w "$(pwd)" image bunx playwright test --config e2e/playwright.config.ts --project="$project" --output "e2e/test-results/$target"
