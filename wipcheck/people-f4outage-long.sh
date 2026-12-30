#!/usr/bin/env bash
# The whole case dispatch-outage, about twelve minutes and the build: people-f4outage-long.sh
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
mkdir -p /work/follower-evidence
LEGION_E2E_CASE_RECEIPTS=/work/follower-evidence/receipts bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --evidence-dir /work/follower-evidence/outage
status=$?
printf 'F4_LONG exit %d after %ss, receipt "%s"\n' "$status" "$SECONDS" "$(cat /work/follower-evidence/receipts 2>/dev/null)"
exit "$status"
