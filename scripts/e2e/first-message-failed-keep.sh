#!/usr/bin/env bash
# Prove a refused kept-lane write cannot start a future role.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
pattern=$(live_rig_subtest_pattern first-message-failed-keep.sh '^TestAFailedKeepDoesNotStartARole$' denied permitted -- "$@")
live_rig_proof 'first message failed keep' first-message-failed-keep "$pattern" \
  "${FIRST_MESSAGE_FAILED_KEEP_EVIDENCE_DIR:-}" pass standin
