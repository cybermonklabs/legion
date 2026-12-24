#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'Usage: %s CASE [--control NAME]\n' "${0##*/}" >&2
  exit 2
}
name='^[a-z0-9]+(-[a-z0-9]+)*$'
if [[ ($# != 1 && $# != 3) || ! $1 =~ $name ]]; then
  usage
fi
control=
if [[ $# == 3 ]]; then
  [[ $2 == --control && $3 =~ $name ]] || usage
  control=$3
fi

root=$(cd "$(dirname "$0")/../../../.." && pwd)
# shellcheck source-path=SCRIPTDIR/../.. source=lib/subreaper.sh
. "$root/scripts/e2e/lib/subreaper.sh"

# A control mutates one rule of Dispatch in a scratch copy of this checkout's packages/envoy, runs
# the case again with its scratch Dispatch built from that copy, and requires the case to fail at
# the control's own assertion. A setup or build failure is no evidence for it.
if [[ -n $control ]]; then
  case "$1/$control" in
    workflow-handover/discard-work-record) assertion='handover discarded the original work record' ;;
    workflow-handover/ignore-management-fence) assertion="old manager's late command acted after handover" ;;
    workflow-handover/move-without-acknowledgement) assertion='a live claim moved without an acknowledged handover' ;;
    partial-work-claim/issue-wide-claim) assertion='source manager lost control of its unrelated task' ;;
    partial-work-claim/accept-both-starts) assertion='single execution:' ;;
    partial-work-claim/report-without-claim) assertion='completion without the current claim was accepted' ;;
    partial-work-claim/parent-approval) assertion='pending-approval row:' ;;
    partial-work-claim/bypass-access) assertion='denied-access row:' ;;
    *)
      printf 'engine-contract: case %s has no control %s\n' "$1" "$control" >&2
      exit 2
      ;;
  esac
  for tool in tar patch; do
    command -v "$tool" >/dev/null || { printf 'engine-contract: %s is required for a control\n' "$tool" >&2; exit 2; }
  done
  # A prebuilt Dispatch would run instead of the mutated copy's (testbuild.PrebuiltEnv).
  if [[ -n ${LEGION_E2E_PREBUILT_ENVOY:-} ]]; then
    printf 'engine-contract: a control builds Dispatch from its mutated copy; unset LEGION_E2E_PREBUILT_ENVOY\n' >&2
    exit 2
  fi
  evidence=${ENGINE_CONTRACT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/engine-contract-$control-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  scratch=$(mktemp -d "${TMPDIR:-/tmp}/engine-contract-$control.XXXXXXXX")
  trap 'rm -rf -- "$scratch"' EXIT
  patch_file=$root/scripts/e2e/controls/engine-contract/$control.patch
  cp "$patch_file" "$evidence/control.patch"
  tar -C "$root" --exclude=node_modules -cf - packages/envoy | tar -C "$scratch" -xf -
  if ! patch --batch --forward --fuzz=0 -p1 -d "$scratch" <"$patch_file" >"$evidence/control-patch.log" 2>&1; then
    printf 'engine-contract: control %s does not apply to this checkout; see %s\n' "$control" "$evidence/control-patch.log" >&2
    exit 2
  fi
  status=0
  ENGINE_CONTRACT_DISPATCH_ROOT=$scratch ENGINE_CONTRACT_EVIDENCE_DIR=$evidence/run \
    bash "$0" "$1" >"$evidence/control.log" 2>&1 || status=$?
  if [[ $status == 0 ]]; then
    printf 'FAIL control %s: case %s passed with the mutation; see %s\n' "$control" "$1" "$evidence/control.log" >&2
    exit 1
  fi
  if ! grep -qF -- "--- FAIL: TestEngineContract/$1 " "$evidence/run/proof.log" 2>/dev/null ||
    ! grep -qF -- "$assertion" "$evidence/run/proof.log"; then
    printf 'FAIL control %s: case %s failed (exit %s) before its assertion "%s"; see %s\n' \
      "$control" "$1" "$status" "$assertion" "$evidence/run/proof.log" >&2
    exit 1
  fi
  printf 'control %s\ncase %s\nassertion %s\nexit %s\n' "$control" "$1" "$assertion" "$status" >"$evidence/control.txt"
  printf 'CONTROL %s: case %s failed at "%s" (exit %s); evidence: %s\n' "$control" "$1" "$assertion" "$status" "$evidence"
  exit 0
fi

# The scratch Dispatch is built from LEGION_E2E_REPO_ROOT's packages/envoy: this checkout, or the
# mutated copy a control names in ENGINE_CONTRACT_DISPATCH_ROOT.
export LEGION_E2E_REPO_ROOT="${ENGINE_CONTRACT_DISPATCH_ROOT:-$root}"
# shellcheck source-path=SCRIPTDIR/../.. source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

live_rig_dispatch_case=$1
if [ "$1" = runtime-token ]; then
  live_rig_allow_case_skip=yes
fi
live_rig_proof "engine contract" engine-contract "^TestEngineContract$/^$1\$" "${ENGINE_CONTRACT_EVIDENCE_DIR:-}"
