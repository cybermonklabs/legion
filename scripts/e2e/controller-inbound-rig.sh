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
  echo 'usage: bash scripts/e2e/controller-inbound-rig.sh [--case messages|pause-resume|delivery-gate | --control pause|resume [--fixture]]' >&2
  exit 2
}

say() { printf '%s\n' "$*"; }

pause_test=TestAPauseAndAResumeReachNoControllerLive
run_case() (
  local scenario=$1 test_name=$2 evidence_dir=$3
  controller_rig_unset_session
  controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
  export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
  # Each case runs on startControllerInboundRig, which starts the checkout's own Dispatch, so the controller's
  # claim comes from edge authority as in production, with the controller delivery gate on. That Dispatch reads
  # ENVOY_CONTROLLER_FEED_RECEIPTS, a right no released envoy-infra grants yet: render the checkout's own grants.
  export LIVE_RIG_GRANTS=${LIVE_RIG_GRANTS:-checkout}
  LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout \
    live_rig_proof "controller inbound $scenario" "controller-inbound-$scenario" "^$test_name\$" \
      "$evidence_dir" pass standin
)

# control_patch SOURCE DIFF CONTROL lays the control's patch over SOURCE, a copy in DIFF, and fails, changing
# nothing, where it does not apply.
control_patch() {
  cp "$root/scripts/e2e/controls/controller-inbound-s7/$3.patch" "$2"
  git -C "$1" apply --check "$2" && git -C "$1" apply "$2"
}

run_control() (
  local control=$1 line kind="project-${1}d" proof
  controller_rig_control ${fixture:+--fixture} controller-inbound "$control" "$2" CONTROLLER_INBOUND_EVIDENCE_DIR \
    control_patch "$pause_test" scripts/e2e/controller-inbound-rig.sh --case pause-resume
  proof=$controller_rig_evidence/proof.log
  line='^[[:space:]]+[^:]+:[0-9]+: controller'
  if [ "$(grep -cE "$line received $kind: session=[^ ]+ event=[^ ]+ seq=[0-9]+\$" "$proof")" != 1 ] ||
    [ "$(grep -cE "$line transcript holds 1 $kind cards: session=[^ ]+\$" "$proof")" != 1 ] ||
    [ "$(grep -cE "$line (received|transcript holds) " "$proof")" != 2 ] ||
    ! grep -q 'completed both audience checks for controller session ' "$proof"; then
    say "FAIL control $control: expected one $kind receipt, one $kind transcript card and nothing else (evidence: $controller_rig_evidence)" >&2
    exit 1
  fi
  say "controller inbound control $control: observed the expected $kind receipt and card (evidence: $controller_rig_evidence)"
)

fixture=''
case $# in
  0) selection=all ;;
  2 | 3)
    case "$1:$2:${3:-}" in
      --case:messages: | --case:pause-resume: | --case:delivery-gate:) selection=$2 ;;
      --control:pause: | --control:resume:) selection=control ;;
      --control:pause:--fixture | --control:resume:--fixture) selection=control fixture=1 ;;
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
  delivery-gate) run_case delivery-gate TestControllerRigDeliveryGateOnLive "$evidence_dir" ;;
  control) run_control "$2" "$evidence_dir" ;;
  all)
    evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-evidence.XXXXXXXX")}
    # Keep each case's verdict: a failure (1, or any status but 0 and 2) outranks a refusal (2), which outranks a pass.
    worst=0
    for scenario in delivery-gate messages pause-resume; do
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
