#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
check=prerequisites
command -v git >/dev/null || fail "git is not on PATH; the driver builds origin's history and each workspace with it"
check_jj
live_daemon_proof 'issue branch after merge' issue-branch-after-merge TestIssueBranchAfterMergeLive \
  "${ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR:-}"
