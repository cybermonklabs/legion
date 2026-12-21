#!/usr/bin/env bash
# Prove a retained message does not lift an operator or controller suspension.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
pattern=$(live_rig_subtest_pattern first-message-suspension.sh '^TestASuspendedRoleKeepsItsHoldOnAnotherMessage$' operator controller -- "$@")
live_rig_proof 'first message suspension' first-message-suspension "$pattern" \
  "${FIRST_MESSAGE_SUSPENSION_EVIDENCE_DIR:-}" pass standin
