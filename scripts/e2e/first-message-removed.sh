#!/usr/bin/env bash
# Prove a first-message start is refused when its role is removed before or after enqueue.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
pattern=$(live_rig_subtest_pattern first-message-removed.sh '^TestARemovedRoleCannotTakeAFirstMessage$' before after -- "$@")
live_rig_proof 'first message removed role' first-message-removed "$pattern" \
  "${FIRST_MESSAGE_REMOVED_EVIDENCE_DIR:-}" pass standin
