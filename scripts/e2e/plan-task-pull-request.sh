#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli

check=prerequisites
command -v git >/dev/null || fail "git is not on PATH; the driver uses it to open the bot's pull request"
check_jj
live_daemon_proof 'plan task pull request' plan-task-pull-request TestPlanTaskPullRequestLive \
  "${PLAN_TASK_PULL_REQUEST_EVIDENCE_DIR:-}"
