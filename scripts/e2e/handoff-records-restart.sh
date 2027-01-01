#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}"
require_dispatch_cli
live_daemon_proof 'handoff records across daemon restart' handoff-records-restart TestHandoffRecordsAcrossDaemonRestart \
  "${HANDOFF_RECORDS_RESTART_EVIDENCE_DIR:-}" 8m
if [ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ]; then
  printf '%s\n' daemon-restart-exact-report-ack excluded-subject-control >>"$LEGION_E2E_CASE_RECEIPTS"
fi
