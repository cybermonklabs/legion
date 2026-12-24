#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'failure on main stands' failure-on-main-stands TestATesterFailureOfWorkOnMainStandsThroughTheCompletionRouteLive \
  "${FAILURE_ON_MAIN_STANDS_EVIDENCE_DIR:-}"
