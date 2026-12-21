#!/usr/bin/env bash
# Prove a future role cannot complete the current worker's phase.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: first-message-completion.sh' >&2
  exit 2
fi
live_rig_proof 'first message completion' first-message-completion '^TestAFutureRoleCannotCompleteTheCurrentPhase$' \
  "${FIRST_MESSAGE_COMPLETION_EVIDENCE_DIR:-}" pass standin
