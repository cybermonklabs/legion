#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

control=''
scenario=escalation-custody
usage() {
  echo 'usage: bash scripts/e2e/controller-inbound-rig.sh [s7 | --control pause|resume]' >&2
  exit 2
}
case $# in
  0) ;;
  1)
    case "$1" in
      s7) scenario=$1 ;;
      *) usage ;;
    esac
    ;;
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
  patch="$root/scripts/e2e/controls/controller-inbound-s7/$control.patch"
  cp "$patch" "$evidence_dir/mutation.diff"
  GIT_CEILING_DIRECTORIES="$kit" git -C "$kit/source" apply "$patch"
  (cd "$kit/source" && bun install --frozen-lockfile) >"$evidence_dir/install.log" 2>&1

  status=0
  env -u GOWORK -u LEGION_E2E_LEGION_BINARY -u LEGION_E2E_PREBUILT_ENVOY \
    CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence_dir" \
    bash "$kit/source/scripts/e2e/controller-inbound-rig.sh" s7 2>&1 |
    tee "$evidence_dir/control.log" || status=${PIPESTATUS[0]}
  if [ "$status" -ne 1 ] ||
    ! grep -Eq '^[[:space:]]*--- FAIL: TestControllerInboundLive/s7 \(' "$evidence_dir/proof.log" ||
    ! grep -Eq "^[[:space:]]+[^:]+:[0-9]+: s7: controller received $kind: session=[^ ]+ event=[^ ]+ input=" "$evidence_dir/proof.log" ||
    [ "$(grep -c -E '^[[:space:]]+[^:]+:[0-9]+: s7: controller ' "$evidence_dir/proof.log")" != 1 ] ||
    ! grep -q 's7: completed both audience checks for controller session ' "$evidence_dir/proof.log" ||
    ! grep -Eq '^ok teardown \(' "$evidence_dir/control.log" ||
    grep -q "the run's sweep of its own processes failed" "$evidence_dir/control.log"; then
    say "FAIL control $control: expected exactly one answered $kind receipt and clean teardown (evidence: $evidence_dir)" >&2
    exit 1
  fi
  say "controller inbound control $control: observed the expected $kind receipt (evidence: $evidence_dir)"
  exit 0
fi

controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
pattern="^TestControllerInboundLive\$/^$scenario\$"
if [ "$scenario" = s7 ]; then
  evidence_dir=${evidence_dir:-$(mktemp -d "${TMPDIR:-/tmp}/controller-inbound-s7-evidence.XXXXXXXX")}
  (
    live_rig_proof 'controller inbound rig' controller-inbound-s7 "$pattern" "$evidence_dir" pass standin
  )
  if ! grep -Eq '^[[:space:]]*--- PASS: TestControllerInboundLive/s7 \(' "$evidence_dir/proof.log"; then
    say "FAIL controller inbound rig: the S7 subtest did not run (evidence: $evidence_dir)" >&2
    exit 1
  fi
  exit 0
fi
live_rig_proof 'controller inbound rig' controller-inbound-rig "$pattern" "$evidence_dir" pass standin
