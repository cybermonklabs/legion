#!/usr/bin/env bash
# Prove a phase task queued behind a worker's own turn reaches it when that turn's end is never read.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: missed-turn-end.sh" >&2
  exit 2
fi
live_rig_proof 'missed turn end' missed-turn-end '^TestAPhaseTaskHeldByAMissedTurnEndReachesItsWorkerLive$' "${MISSED_TURN_END_EVIDENCE_DIR:-}" pass standin
