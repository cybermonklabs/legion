#!/usr/bin/env bash
# Runs the same mid-turn proof against the daemon at this checkout's main base.
# See docs/mid-turn-task.md for the expected failure and its evidence.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

[ $# -eq 0 ] || refuse 'usage: bash scripts/e2e/mid-turn-task.sh'
[[ ${LEGION_OMP_PATH:-} == /* && -x $LEGION_OMP_PATH ]] ||
  refuse 'LEGION_OMP_PATH must name an absolute executable Oh My Pi path'
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
export LEGION_E2E_REPO_ROOT="$root"

live_daemon_proof 'mid-turn task' mid-turn-task TestANewerTaskIsTakenAndSettledInTheRunningPaneLive \
  "${MID_TURN_TASK_EVIDENCE_DIR:-}"
