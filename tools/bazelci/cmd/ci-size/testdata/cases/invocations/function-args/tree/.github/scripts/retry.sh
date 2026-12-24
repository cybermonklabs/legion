#!/bin/bash
set -euo pipefail
# retry runs the words after its count, under timeout; never is defined and not called.
retry() {
  local tries=$1
  shift
  timeout -k 5 600 nice -n 5 "$@"
}
never() {
  "$@"
}
retry 3 bunx playwright test --config e2e/playwright.config.ts --project=retried
