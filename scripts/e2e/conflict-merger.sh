#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'conflict merger' conflict-merger TestAConflictPastTheReviewIsTheMergersLive \
  "${CONFLICT_MERGER_EVIDENCE_DIR:-}"
