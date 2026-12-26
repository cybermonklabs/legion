#!/bin/bash
set -euo pipefail
web= legacy=
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case $1 in
    --web) web=$2 ;;
    --legacy) legacy=$2 ;;
    *) exit 2 ;;
  esac
  shift 2
done
shift
export DISPATCH_E2E_WEB=$web
[ -z "$legacy" ] || export DISPATCH_E2E_LEGACY=$legacy/web
exec bunx playwright test --config e2e/playwright.config.ts "$@"
