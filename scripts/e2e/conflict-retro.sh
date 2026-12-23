#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'conflict retro' conflict-retro TestAForwardMergeInRetroAsksNoReviewLive \
  "${CONFLICT_RETRO_EVIDENCE_DIR:-}"
