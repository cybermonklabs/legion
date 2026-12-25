#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo 'FAIL setup: notice-core-rig.sh takes no arguments' >&2
  exit 2
fi

export LEGION_E2E_REPO_ROOT="$root"
live_rig_proof 'notice core rig' notice-core-rig '^TestANoticeItsRecipientCannotTakeReachesOnlyItsIssuePageLive$' "${NOTICE_CORE_RIG_EVIDENCE_DIR:-}" pass standin
