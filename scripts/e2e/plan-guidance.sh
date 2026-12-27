#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
[ -n "${LEGION_TEST_BUILD_BAZEL:-}" ] || export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
case "$*" in
  '' | --control | --guided) ;;
  *) refuse "unknown arguments '$*': the one argument this script takes is --control or --guided, which runs the control or the proof alone" ;;
esac
# shellcheck source-path=SCRIPTDIR source=lib/process-tree.sh
. "$root/scripts/e2e/lib/process-tree.sh"
LEGION_OMP_PATH=${LEGION_OMP_PATH:-${LEGION_TEST_OMP:-}}
[ -n "$LEGION_OMP_PATH" ] ||
  refuse "LEGION_OMP_PATH is required: legion config check validates the real Oh My Pi launcher"
LEGION_OMP_PATH=$(native_program "$LEGION_OMP_PATH") || refuse "$LEGION_OMP_PATH"
export LEGION_OMP_PATH
LEGION_GIT_PATH=$(first_native git) || refuse "$LEGION_GIT_PATH"
LEGION_JJ_PATH=$(first_native jj) || refuse "$LEGION_JJ_PATH"
LEGION_GH_PATH=$(first_native gh) || refuse "$LEGION_GH_PATH"
LEGION_TMUX_PATH=$(first_native tmux) || refuse "$LEGION_TMUX_PATH"
export LEGION_GIT_PATH LEGION_JJ_PATH LEGION_GH_PATH LEGION_TMUX_PATH
if [ -n "${LEGION_TEST_BUILD_LEGION:-}" ] && [ -z "${LEGION_E2E_LEGION_BINARY:-}" ]; then
  mkdir "$TEST_TMPDIR/legion-bin" "$TEST_TMPDIR/home"
  ln -s "$(runfile "$LEGION_TEST_BUILD_LEGION")" "$TEST_TMPDIR/legion-bin/legion"
  ln -s "$(runfile "$LEGION_TEST_BUILD_LEGIOND")" "$TEST_TMPDIR/legion-bin/legiond"
  export LEGION_E2E_LEGION_BINARY=$TEST_TMPDIR/legion-bin/legion HOME=$TEST_TMPDIR/home
fi
evidence_root=${PLAN_GUIDANCE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-plan-guidance-evidence.XXXXXXXX")}
if [ "$*" = --control ]; then
  live_daemon_proof 'plan guidance control' plan-guidance-control TestPlanGuidanceControlLive "$evidence_root/control"
else
  [ "$*" = --guided ] || PLAN_GUIDANCE_EVIDENCE_DIR=$evidence_root bash "$0" --control
  live_daemon_proof 'plan guidance' plan-guidance TestPlanGuidanceLive "$evidence_root/run"
fi
