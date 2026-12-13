#!/usr/bin/env bash
# scripts/e2e/engine-limits-timing/run.sh [PLAYWRIGHT ARGS...]: c-engine-limits' browser readings
# (scripts/e2e/docs/engine-limits-timing.md). It copies engine-limits-timing.e2e.ts into
# packages/dispatch/e2e of the checkout it runs in, runs that row alone in Chromium with one
# worker, and removes the copy, so the row never joins the browser suite. A commit whose e2e
# directory lacks a helper the row imports fails at its import.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=${ENGINE_LIMITS_CHECKOUT:-$(cd -- "$here/../../.." && pwd)}
row=$root/packages/dispatch/e2e/engine-limits-timing.e2e.ts
[ ! -e "$row" ] || { echo "$0: $row already exists; remove it first" >&2; exit 2; }
cp -- "$here/engine-limits-timing.e2e.ts" "$row"
trap 'rm -f -- "$row"' EXIT
cd -- "$root/packages/dispatch"
bun run e2e -- --project=chromium e2e/engine-limits-timing.e2e.ts --workers=1 --retries=0 "$@"
