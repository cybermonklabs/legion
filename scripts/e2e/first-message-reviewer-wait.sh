#!/usr/bin/env bash
# Prove a reviewer's first message waits for its issue's recorded pull request.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: first-message-reviewer-wait.sh" >&2
  exit 2
fi
live_rig_proof 'first message reviewer wait' first-message-reviewer-wait '^TestAReviewerFirstMessageWaitsForItsPullRequest$' "${FIRST_MESSAGE_REVIEWER_WAIT_EVIDENCE_DIR:-}" pass standin
