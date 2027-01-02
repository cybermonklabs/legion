#!/usr/bin/env bash
# usage: bash scripts/e2e/drives/stopped-role/drive.sh [OUT]
#   The stopped-role drive (INFRA-6163, for INFRA-204 / INFRA-6630). Not for merge.
#   Run it as the command of the services-only stack:
#     bun scripts/e2e/agent-system.ts --binaries DIR --services-only -- \
#       bash scripts/e2e/drives/stopped-role/drive.sh [OUT]
#   It needs AGENT_SYSTEM (set by agent-system.ts), bun and psql; Chromium for the pages.
#   It writes OUT/<case>/..., OUT/summary.json and OUT/drive.log (OUT: /work/out/case).
#   It runs about 65-85 minutes: the failed case waits out the listener's one-hour keep.
#   Optional settings: STOPPED_ROLE_CASES (failed,delivered), STOPPED_ROLE_ISSUER,
#   STOPPED_ROLE_FAILED_MARGIN_S (1200), CHROME_BIN. See drive.ts.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=${1:-${STOPPED_ROLE_OUT:-/work/out/case}}
driver=${STOPPED_ROLE_DRIVER:-$here/drive.ts}
mkdir -p "$out"
out=$(cd "$out" && pwd)

if [[ ! -f $driver ]]; then
  echo "stopped-role drive: $driver is missing; copy drive.ts beside drive.sh" >&2
  exit 2
fi
if [[ -z ${AGENT_SYSTEM:-} || ! -f $AGENT_SYSTEM ]]; then
  echo "stopped-role drive: AGENT_SYSTEM names no file; run this as the command of agent-system.ts" >&2
  exit 2
fi
for tool in bun psql; do
  command -v "$tool" >/dev/null || echo "stopped-role drive: $tool is not on PATH" >&2
done

# Run from OUT so no bunfig.toml of the checkout applies to the driver.
cd "$out"
exec bun "$driver" "$out"
