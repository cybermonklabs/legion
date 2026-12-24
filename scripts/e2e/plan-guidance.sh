#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
case "$*" in
  '' | --control) ;;
  *) refuse "unknown arguments '$*': the one argument this script takes is --control, which runs the control alone" ;;
esac
# shellcheck source-path=SCRIPTDIR source=lib/process-tree.sh
. "$root/scripts/e2e/lib/process-tree.sh"
[ -n "${LEGION_OMP_PATH:-}" ] ||
  refuse "LEGION_OMP_PATH is required: legion config check validates the real Oh My Pi launcher"
LEGION_OMP_PATH=$(native_program "$LEGION_OMP_PATH") || refuse "$LEGION_OMP_PATH"
export LEGION_OMP_PATH
LEGION_GIT_PATH=$(first_native git) || refuse "$LEGION_GIT_PATH"
LEGION_JJ_PATH=$(first_native jj) || refuse "$LEGION_JJ_PATH"
LEGION_GH_PATH=$(first_native gh) || refuse "$LEGION_GH_PATH"
LEGION_TMUX_PATH=$(first_native tmux) || refuse "$LEGION_TMUX_PATH"
export LEGION_GIT_PATH LEGION_JJ_PATH LEGION_GH_PATH LEGION_TMUX_PATH
evidence_root=${PLAN_GUIDANCE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-plan-guidance-evidence.XXXXXXXX")}
if [ "$*" = --control ]; then
  live_daemon_proof 'plan guidance control' plan-guidance-control TestPlanGuidanceControlLive "$evidence_root/control"
else
  PLAN_GUIDANCE_EVIDENCE_DIR=$evidence_root bash "$0" --control
  live_daemon_proof 'plan guidance' plan-guidance TestPlanGuidanceLive "$evidence_root/run"
fi
