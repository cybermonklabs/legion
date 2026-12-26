#!/bin/bash
set -euo pipefail
specs=()
for spec in "$@"; do
  escaped=$(printf '%s' "$spec" | sed 's/[][(){}.^$*+?|\\]/\\&/g')
  specs+=("(^|/)$escaped\$")
done
if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
else
  work=$(mktemp -d /tmp/suite.XXXXXX)
fi
bunx playwright test --config e2e/playwright.config.ts --output "$work/test-results" "${specs[@]}"
