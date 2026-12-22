#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

usage() {
  printf '%s\n' 'Usage: goal-check-live.sh [--stage-only] [--part check|faulty|clean|role] [--control suppressed|summary-only|false-link|role]'
}

part=check
control=''
mode=live
while (($#)); do
  case "$1" in
    --stage-only) mode=stage; shift ;;
    --part) (($# >= 2)) || refuse '--part needs a value'; part=$2; shift 2 ;;
    --control) (($# >= 2)) || refuse '--control needs a value'; control=$2; shift 2 ;;
    --help|-h) usage; exit 0 ;;
    *) refuse "unknown argument: $1" ;;
  esac
done
case "$part:$control" in
  check:|faulty:|clean:|check:suppressed|check:summary-only|check:false-link|role:|role:role) ;;
  *) refuse "invalid part or control: $part:$control" ;;
esac
if [[ $mode == stage && ( $part != check || -n $control ) ]]; then
  refuse '--stage-only stages both check fixtures; omit --part and --control'
fi
for tool in curl jq; do
  command -v "$tool" >/dev/null || refuse "$tool is required for the scratch GitHub reads"
done
if [[ $mode == stage ]]; then
  label='goal check staging'
  model=standin
  unset LEGION_E2E_MODEL_KEY_FILE LEGION_E2E_MODEL_KEY_COMMAND
else
  label="goal check $part${control:+ control $control}"
  model=gateway
  if [[ -z ${LEGION_E2E_MODEL_KEY_COMMAND:-}${LEGION_E2E_MODEL_KEY_FILE:-} ]]; then
    export LEGION_E2E_MODEL_KEY_FILE=/var/run/model-gateway-key/key
  fi
fi
unset ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN
export GOAL_CHECK_MODE=$mode GOAL_CHECK_PART=$part GOAL_CHECK_CONTROL=$control
# The proof's evidence stays outside the wrapper-owned scratch tree.
evidence_dir=''
if [[ -n ${GOAL_CHECK_EVIDENCE_DIR:-} ]]; then
  mkdir -p -- "$GOAL_CHECK_EVIDENCE_DIR"
  evidence_dir=$(mktemp -d "$GOAL_CHECK_EVIDENCE_DIR/run.XXXXXXXX")
fi
live_rig_proof "$label" goal-check-live '^TestGoalCheckLive$' "$evidence_dir" pass "$model"
