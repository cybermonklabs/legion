#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'handoff records across daemon restart' handoff-records-restart TestHandoffRecordsAcrossDaemonRestart \
  "${HANDOFF_RECORDS_RESTART_EVIDENCE_DIR:-}" 8m
