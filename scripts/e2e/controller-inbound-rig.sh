#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

usage() {
  echo 'usage: bash scripts/e2e/controller-inbound-rig.sh [--case messages|pause-resume | --control pause|resume]' >&2
  exit 2
}

say() { printf '%s\n' "$*"; }

pause_test=TestAPauseAndAResumeReachNoControllerLive
run_case() (
  local scenario=$1 test_name=$2 evidence_dir=$3
  local dispatch_mode=''
  if [ "$scenario" = messages ]; then
    dispatch_mode=checkout
  fi
  controller_rig_unset_session
  controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
  export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
  LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH="$dispatch_mode" \
    live_rig_proof "controller inbound $scenario" "controller-inbound-$scenario" "^$test_name\$" \
      "$evidence_dir" pass standin
)

run_control() (
  local control=$1 evidence_dir=$2 kit status=0 line kind="project-${1}d"
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    say 'A control must build its test driver from the mutated sources. Unset LIVE_RIG_PREBUILT.' >&2
    exit 2
  fi
  evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-$control-evidence.XXXXXXXX")}
  mkdir -p "$evidence_dir"
  evidence_dir=$(realpath "$evidence_dir")
  if [ -e "$evidence_dir/proof.log" ] || [ -e "$evidence_dir/mutation.diff" ]; then
    say 'Use a new evidence directory for each control.' >&2
    exit 2
  fi
  kit=$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-control.XXXXXXXX")
  trap 'rm -rf -- "$kit"' EXIT
  say "scratch sources: $kit/source"
  controller_rig_scratch_copy "$kit/source"
  local control_dir="$root/scripts/e2e/controls/controller-inbound-s7"
  cp "$control_dir/$control.patch" "$evidence_dir/mutation.diff"
  local refused
  if ! refused=$(GIT_CEILING_DIRECTORIES="$kit" git -C "$kit/source" apply --check "$evidence_dir/mutation.diff" 2>&1); then
    printf '%s\n' "$refused" >&2
    say "control could not be applied: $control.patch does not apply to this checkout, so the control ran nothing (evidence: $evidence_dir)" >&2
    exit 2
  fi
  GIT_CEILING_DIRECTORIES="$kit" git -C "$kit/source" apply "$evidence_dir/mutation.diff"
  (cd "$kit/source" && bun install --frozen-lockfile) >"$evidence_dir/install.log" 2>&1

  env -u GOWORK -u LEGION_E2E_LEGION_BINARY -u LEGION_E2E_PREBUILT_ENVOY \
    LIVE_RIG_CHECKOUT_GIT="$root" LIVE_RIG_SOURCE_REVISION="$(git -C "$root" rev-parse --verify HEAD)" \
    CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence_dir" \
    bash "$kit/source/scripts/e2e/controller-inbound-rig.sh" --case pause-resume 2>&1 |
    tee "$evidence_dir/control.log" || status=${PIPESTATUS[0]}
  line='^[[:space:]]+[^:]+:[0-9]+: controller'
  if [ "$status" -ne 1 ] ||
    ! grep -Eq "^--- FAIL: $pause_test \(" "$evidence_dir/proof.log" ||
    [ "$(grep -cE "$line received $kind: session=[^ ]+ event=[^ ]+ seq=[0-9]+\$" "$evidence_dir/proof.log")" != 1 ] ||
    [ "$(grep -cE "$line transcript holds 1 $kind cards: session=[^ ]+\$" "$evidence_dir/proof.log")" != 1 ] ||
    [ "$(grep -cE "$line (received|transcript holds) " "$evidence_dir/proof.log")" != 2 ] ||
    ! grep -q 'completed both audience checks for controller session ' "$evidence_dir/proof.log" ||
    ! grep -Eq '^ok teardown \(' "$evidence_dir/control.log" ||
    grep -q "the run's sweep of its own processes failed" "$evidence_dir/control.log"; then
    say "FAIL control $control: expected one $kind receipt, one $kind transcript card, nothing else and a clean teardown (evidence: $evidence_dir)" >&2
    exit 1
  fi
  say "controller inbound control $control: observed the expected $kind receipt and card (evidence: $evidence_dir)"
)

case $# in
  0) selection=both ;;
  2)
    case "$1:$2" in
      --case:messages | --case:pause-resume) selection=$2 ;;
      --control:pause | --control:resume) selection=control ;;
      *) usage ;;
    esac
    ;;
  *) usage ;;
esac

controller_rig_omp_binary
evidence_dir=${CONTROLLER_INBOUND_EVIDENCE_DIR:-}
case "$selection" in
  messages) run_case messages TestControllerInboundLive "$evidence_dir" ;;
  pause-resume) run_case pause-resume "$pause_test" "$evidence_dir" ;;
  control) run_control "$2" "$evidence_dir" ;;
  both)
    evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-evidence.XXXXXXXX")}
    # Keep each case's verdict: a failure (1, or any status but 0 and 2) outranks a refusal (2), which outranks a pass.
    worst=0
    for scenario in messages pause-resume; do
      status=0
      CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence_dir/$scenario" bash "$0" --case "$scenario" || status=$?
      case $status in
        0) ;;
        2) [ "$worst" -eq 1 ] || worst=2 ;;
        *) worst=1 ;;
      esac
    done
    exit "$worst"
    ;;
esac
