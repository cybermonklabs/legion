#!/usr/bin/env bash
# Land an outstanding forward merge in retro after the reviewer's approval and architect's
# sign-off. The live daemon must ask no new review, then start the merger at the merged head once
# retro completes, with no approval wait. Inputs, external stand-ins and the run are the same as
# conflict-accepting.sh; CONFLICT_RETRO_EVIDENCE_DIR keeps this proof's transcript and daemon log.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'conflict retro' conflict-retro TestAForwardMergeInRetroAsksNoReviewLive \
  "${CONFLICT_RETRO_EVIDENCE_DIR:-}"
