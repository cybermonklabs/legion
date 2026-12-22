#!/usr/bin/env bash
# Prove that kept messages for an unassigned role and an unknown issue do not launch workers.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: first-message-scope.sh' >&2
  exit 2
fi
live_rig_proof 'first message scope' first-message-scope '^TestFirstMessageRejectsUnassignedAndUnknownLive$' \
  "${FIRST_MESSAGE_SCOPE_EVIDENCE_DIR:-}" pass standin
