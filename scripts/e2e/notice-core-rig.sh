#!/usr/bin/env bash
# Run the notice core acceptance proof on a real daemon, listener, Dispatch and local panes.
# Run on an isolated Linux host with loopback PostgreSQL and the pinned Oh My Pi.
# See scripts/e2e/docs/notice-core-rig.md for prerequisites and the controller control.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo 'FAIL setup: notice-core-rig.sh takes no arguments' >&2
  exit 2
fi

export LEGION_E2E_REPO_ROOT="$root"
live_rig_proof 'notice core rig' notice-core-rig '^TestANoticeItsRecipientCannotTakeReachesItsIssuePageAndOneAlertLive$' "${NOTICE_CORE_RIG_EVIDENCE_DIR:-}" pass standin
