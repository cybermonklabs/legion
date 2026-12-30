#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
export LEGION_E2E_CHECKOUT_ROOT="$root"
live_daemon_proof 'phase entry converge' phase-entry-converge TestAPhaseEntryConvergesOnARunningDaemonLive \
  "${PHASE_ENTRY_CONVERGE_EVIDENCE_DIR:-}" 60s
