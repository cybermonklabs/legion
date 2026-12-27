#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

test_name=TestAPauseAndAResumeReachNoControllerLive
control=''
usage() {
  echo 'usage: bash scripts/e2e/controller-inbound-rig.sh [--control pause|resume]' >&2
  exit 2
}
case $# in
  0) ;;
  2)
    [ "$1" = --control ] || usage
    control=$2
    case "$control" in
      pause) kind=project-paused ;;
      resume) kind=project-resumed ;;
      *) usage ;;
    esac
    ;;
  *) usage ;;
esac
say() { printf '%s\n' "$*"; }
controller_rig_omp_binary
controller_rig_unset_session
evidence_dir=${CONTROLLER_INBOUND_EVIDENCE_DIR:-}
if [ -n "$control" ]; then
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    say 'A control must build its test driver from the mutated sources; unset LIVE_RIG_PREBUILT.' >&2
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
  say "scratch sources: $kit/source"
  controller_rig_scratch_copy "$kit/source"
  control_dir="$root/scripts/e2e/controls/controller-inbound-s7"
  cat "$control_dir/publisher.patch" "$control_dir/$control.patch" >"$evidence_dir/mutation.diff"
  GIT_CEILING_DIRECTORIES="$kit" git -C "$kit/source" apply "$evidence_dir/mutation.diff"
  (cd "$kit/source" && bun install --frozen-lockfile) >"$evidence_dir/install.log" 2>&1

  status=0
  env -u GOWORK -u LEGION_E2E_LEGION_BINARY -u LEGION_E2E_PREBUILT_ENVOY \
    CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence_dir" \
    bash "$kit/source/scripts/e2e/controller-inbound-rig.sh" 2>&1 |
    tee "$evidence_dir/control.log" || status=${PIPESTATUS[0]}
  line='^[[:space:]]+[^:]+:[0-9]+: controller'
  if [ "$status" -ne 1 ] ||
    ! grep -Eq "^--- FAIL: $test_name \(" "$evidence_dir/proof.log" ||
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
  exit 0
fi

controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
export LEGION_E2E_CHECKOUT_ROOT="$root"
live_rig_proof 'controller inbound rig' controller-inbound-rig "^$test_name\$" "$evidence_dir" pass standin
