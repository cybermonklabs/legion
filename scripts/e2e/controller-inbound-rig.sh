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
  echo 'usage: bash scripts/e2e/controller-inbound-rig.sh [--case messages|pause-resume | --control pause|resume|inbox-only]' >&2
  exit 2
}

say() { printf '%s\n' "$*"; }

pause_test=TestAPauseAndAResumeReachNoControllerLive
run_case() (
  local scenario=$1 test_name=$2 evidence_dir=$3 expect=${4:-pass} control=${5:-}
  local dispatch_mode=''
  if [ "$scenario" = messages ]; then
    dispatch_mode=checkout
  fi
  controller_rig_unset_session
  controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
  export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
  CONTROLLER_INBOUND_CONTROL="$control" LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH="$dispatch_mode" \
    live_rig_proof "controller inbound $scenario" "controller-inbound-$scenario" "^$test_name\$" \
      "$evidence_dir" "$expect" standin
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

run_inbox_control() (
  local evidence_dir=$1 line session event seq
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    say 'The inbox-only control must build the driver from the checkout. Unset LIVE_RIG_PREBUILT.' >&2
    exit 2
  fi
  evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-inbox-only.XXXXXXXX")}
  if [ -e "$evidence_dir/proof.log" ]; then
    say 'Use a new evidence directory for the inbox-only control.' >&2
    exit 2
  fi
  run_case messages 'TestControllerInboundLive$/^keep-addressed-contact' "$evidence_dir" fail inbox-only || exit
  local proof_log="$evidence_dir/proof.log"
  line='inbox-only control stored for '
  if [ "$(grep -cF "$line" "$proof_log")" != 1 ]; then
    say "FAIL inbox-only control: expected one stored replay (evidence: $evidence_dir)" >&2
    exit 1
  fi
  read -r session event seq < <(awk -v line="$line" 'index($0, line) {print $(NF-2), $(NF-1), $NF}' "$proof_log")
  session=${session%:}
  if ! grep -qFx -- 'FAIL' "$proof_log" ||
    ! grep -qF "inbox-only control left the eight transcript inputs and turns unchanged in $session" "$proof_log" ||
    [ "$(grep -cF "controller inbox $session: matched Dispatch message " "$proof_log")" != 1 ] ||
    ! grep -qF "inbox-delta: controller inbox $session: unexpected duplicate receipt event=\"${event#event=}\" $seq" "$proof_log"; then
    say "FAIL inbox-only control: expected rejection of the stored replay with eight transcript turns (evidence: $evidence_dir)" >&2
    exit 1
  fi
  say "controller inbound control inbox-only: rejected the stored replay without a new transcript input (evidence: $evidence_dir)"
)

case $# in
  0) selection=both ;;
  2)
    case "$1:$2" in
      --case:messages | --case:pause-resume) selection=$2 ;;
      --control:pause | --control:resume) selection=control ;;
      --control:inbox-only) selection=inbox-only ;;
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
  inbox-only) run_inbox_control "$evidence_dir" ;;
  both)
    evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-evidence.XXXXXXXX")}
    failed=0
    CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence_dir/messages" bash "$0" --case messages || failed=1
    CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence_dir/pause-resume" bash "$0" --case pause-resume || failed=1
    exit "$failed"
    ;;
esac
