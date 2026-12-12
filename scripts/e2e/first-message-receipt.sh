#!/usr/bin/env bash
# Run the first-message receipt proof against the current listener and Dispatch.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: first-message-receipt.sh" >&2
  exit 2
fi
live_rig_proof 'first message receipt' first-message-receipt '^(TestFirstMessageStartsFutureRolesLive|TestAReviewerFirstMessageWaitsForItsPullRequest)$' "${FIRST_MESSAGE_RECEIPT_EVIDENCE_DIR:-}" pass standin
