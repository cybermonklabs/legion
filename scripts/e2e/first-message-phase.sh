#!/usr/bin/env bash
# Prove a phase start waits for an earlier first message.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: first-message-phase.sh" >&2
  exit 2
fi
live_rig_proof 'first message phase' first-message-phase '^TestFirstMessagePrecedesPhaseWorkLive$' "${FIRST_MESSAGE_PHASE_EVIDENCE_DIR:-}" pass standin
