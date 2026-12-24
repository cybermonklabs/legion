#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd -P)
case_name=$1
shift
source_root=$root head='' kit='' row='' control_source='' control_kit='' cutover_control='' cutover_tier=dispatch
while [[ $# -gt 0 ]]; do
  case $1 in
    --help)
      printf 'Usage: engine-cases.sh %s [--source CHECKOUT] [--head SHA] [--kit DIR] [--row ROW] [--control-source CHECKOUT] [--control-kit DIR]\n' "$case_name"
      [ "$case_name" != v-blocker-cutover ] || printf '%s\n' 'Full cutover: add --launch without --row. --control premature|intermediate selects a failing control.'
      exit 0 ;;
    --launch) cutover_tier=launch; shift ;;
    --source|--head|--kit|--row|--control-source|--control-kit|--control)
      [[ $# -ge 2 && -n $2 ]] || exit 2
      case $1 in
        --source) source_root=$2 ;;
        --head) head=$2 ;;
        --kit) kit=$2 ;;
        --row) row=$2 ;;
        --control-source) control_source=$2 ;;
        --control-kit) control_kit=$2 ;;
        --control) [[ $2 = premature || $2 = intermediate ]] || exit 2; cutover_control=$2 ;;
      esac
      shift 2 ;;
    *) printf 'Unknown case option: %s\n' "$1" >&2; exit 2 ;;
  esac
done
unknown() { printf 'UNKNOWN: %s\n' "$*"; exit 3; }
source_root=$(cd "$source_root" && pwd -P)

rig() {
  local scenario=$1 expect=$2 checkout=$3 binaries=$4
  local -a opts=(--scenario "$scenario" --expect "$expect" --source "$checkout")
  [[ -z $binaries ]] || opts+=(--kit "$binaries")
  env ENGINE_CASE_HEAD="$head" GOMAXPROCS=2 GOFLAGS="${GOFLAGS:-} -p=2" bash "$root/scripts/e2e/single-node-acceptance.sh" "${opts[@]}"
}

case $case_name:$row in
  v-start-once:retired-routes)
    control_evidence=$(mktemp -d "${TMPDIR:-/tmp}/e7-legacy-status.XXXXXXXX")
    SINGLE_NODE_EVIDENCE_DIR="$control_evidence" head='' rig v-start-once legacy-status-control "$control_source" "$control_kit"
    rig "$case_name" "$row" "$source_root" "$kit" ;;
  v-tree-stop:local-tree|v-engine-issue-slots:committed-rank|v-engine-admission-grant:one-slot|v-engine-admission-grant:grant-boundary|v-unplanned-takeover:adopted-admission|v-engine-admission-grant:status-only|v-engine-admission-grant:stop-at-receipt|v-engine-admission-grant:boot-repair|v-engine-legacy-replacements:blocker-gap|v-engine-legacy-replacements:rank-gap|v-engine-issue-slots:wait-retains-slot)
    rig "$case_name" "$row" "$source_root" "$kit" ;;
  v-engine-legacy-replacements:committed-rank)
    rig v-engine-issue-slots committed-rank "$source_root" "$kit" ;;
  v-blocker-cutover:blocker-edits|v-blocker-cutover:protected-delivery|v-unplanned-takeover:custody-race)
    case $row in
      blocker-edits) dispatch_case=eligibility ;;
      protected-delivery) dispatch_case=protected-delivery ;;
      custody-race) dispatch_case=unplanned-custody ;;
    esac
    exec env ENGINE_CASE_SOURCE="$source_root" ENGINE_CASE_HEAD="$head" ENGINE_CASE_LABEL="$case_name/$row (row only)" \
      bash "$root/scripts/e2e/engine-cases/dispatch/engine-contract.sh" "$dispatch_case" ;;
  v-unplanned-takeover:)
    unknown 'choose --row custody-race for the Dispatch sequence fence or --row adopted-admission for the live competing architects and child reservation' ;;
  v-start-once:)
    unknown 'start-once needs scoped parent/controller actors, dependency resolution at assignment, and a restart before the first take; --row retired-routes runs the route census only' ;;
  v-tree-stop:)
    unknown 'tree-stop needs a second project daemon and a taken-over descendant; --row local-tree runs the local subtree row only' ;;
  v-blocker-cutover:)
    . "$root/scripts/e2e/engine-cases/e7/dispatch.sh"
    dispatch_case=$(e7_cutover_case "$cutover_control" "$cutover_tier")
    cutover_label=v-blocker-cutover
    if [[ $cutover_tier = dispatch ]]; then
      cutover_label+=" (Dispatch row only)"
    fi
    if [[ -n $cutover_control ]]; then
      cutover_label+=" ($cutover_control control)"
    fi
    exec env ENGINE_CASE_SOURCE="$source_root" ENGINE_CASE_HEAD="$head" ENGINE_CASE_LABEL="$cutover_label" \
      bash "$root/scripts/e2e/engine-cases/dispatch/engine-contract.sh" "$dispatch_case" ;;
  v-engine-admission-grant:)
    unknown 'choose a specific grant row: grant-boundary, one-slot, status-only, stop-at-receipt, or boot-repair' ;;
  v-engine-issue-slots:)
    unknown 'choose --row committed-rank for committed admission order, or --row wait-retains-slot for a real worker wait and wake' ;;
  v-engine-legacy-replacements:)
    unknown 'full legacy-replacements needs the old daemon fallback and mode/receipt fence; --row blocker-gap proves blocker-edit loss and recovery, --row committed-rank proves committed order' ;;
  *) printf 'Unknown row for %s: %s\n' "$case_name" "$row" >&2; exit 2 ;;
esac
