#!/usr/bin/env bash
# Prove a closed or lingering tree does not start a future role for a kept message.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
pattern=$(live_rig_subtest_pattern first-message-lifecycle.sh '^TestAClosedOrLingeringTreeCannotTakeAFirstMessage$' closed lingering -- "$@")
live_rig_proof 'first message tree lifecycle' first-message-lifecycle "$pattern" \
  "${FIRST_MESSAGE_LIFECYCLE_EVIDENCE_DIR:-}" pass standin
