#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd -P)
case_name=$1
shift
source_root='' head='' kit='' row='' control_source='' control_kit='' cutover_control='' cutover_tier=dispatch
while [[ $# -gt 0 ]]; do
  case $1 in
    --help)
      printf 'Usage: engine-cases.sh %s --source CHECKOUT --head SHA [--kit DIR] [--row ROW] [--control-source CHECKOUT] [--control-kit DIR]\n' "$case_name"
      [ "$case_name" != v-blocker-cutover ] || printf '%s\n' 'Full cutover: add --launch and omit --row and --kit. --control premature|intermediate selects a failing control.'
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
if [[ ( -n $cutover_control || $cutover_tier = launch ) && $case_name:$row != v-blocker-cutover: ]]; then
  printf '%s\n' '--launch and --control apply only to v-blocker-cutover without --row.' >&2
  exit 2
fi
unknown() { printf 'UNKNOWN: %s\n' "$*"; exit 3; }
[[ $head =~ ^[0-9a-f]{40}$ ]] || unknown 'give the exact integrated build with --head SHA'
[[ -n $source_root && -d $source_root/packages/daemon ]] || unknown 'the source does not contain the Legion daemon checkout'
source_root=$(cd "$source_root" && pwd -P)
actual=$(git -C "$source_root" rev-parse HEAD) || unknown 'could not read the source revision'
[[ $actual == "$head" ]] || unknown "source is $actual, not the requested build $head"
changes=$(git -C "$source_root" status --porcelain) || unknown 'could not read the source worktree state'
[[ -z $changes ]] || unknown 'the source worktree must match the requested build'

rig() {
  local scenario=$1 expect=$2 checkout=$3 binaries=$4
  local -a opts=(--scenario "$scenario" --expect "$expect" --source "$checkout")
  [[ -z $binaries ]] || opts+=(--kit "$binaries")
  env GOMAXPROCS=2 GOFLAGS="${GOFLAGS:-} -p=2" bash "$root/scripts/e2e/single-node-acceptance.sh" "${opts[@]}"
}

if [[ -n $control_source$control_kit && $case_name:$row != v-start-once:retired-routes ]]; then
  printf '%s\n' 'The historical status control applies only to v-start-once --row retired-routes.' >&2
  exit 2
fi

case $case_name:$row in
  v-start-once:retired-routes)
    legacy=385ccfb243df64ff10d3ef5fc01a4f097e5af3e9
    [[ -n $control_source ]] || unknown "retired-routes needs --control-source at the last pre-retirement commit $legacy"
    old=$(git -C "$control_source" rev-parse HEAD) || unknown 'could not read the legacy status control checkout'
    [[ $old == "$legacy" ]] || unknown "legacy status control is at $old, not $legacy"
    changes=$(git -C "$control_source" status --porcelain) || unknown 'could not read the legacy status control worktree'
    [[ -z $changes ]] || unknown 'the legacy status control checkout differs from its recorded build'
    [[ ${TMPDIR:-} = /* && -d $TMPDIR ]] || unknown 'set TMPDIR to the private rig directory'
    control_evidence=$(mktemp -d "${TMPDIR%/}/e7-legacy-status.XXXXXXXX")
    SINGLE_NODE_EVIDENCE_DIR="$control_evidence" rig v-start-once legacy-status-control "$control_source" "$control_kit"
    grep -qF 'CONTROL: the legacy Legion CLI moved' "$control_evidence/transcript.log" ||
      unknown "the real former route did not apply a status change; see $control_evidence"
    rig "$case_name" "$row" "$source_root" "$kit" ;;
  v-tree-stop:local-tree|v-engine-issue-slots:committed-rank|v-engine-admission-grant:one-slot|v-engine-admission-grant:grant-boundary|v-unplanned-takeover:adopted-admission)
    rig "$case_name" "$row" "$source_root" "$kit" ;;
  v-engine-legacy-replacements:committed-rank)
    rig v-engine-issue-slots committed-rank "$source_root" "$kit" ;;
  v-engine-admission-grant:status-only|v-engine-admission-grant:stop-at-receipt|v-engine-admission-grant:boot-repair|v-engine-legacy-replacements:blocker-gap|v-engine-legacy-replacements:rank-gap|v-engine-capacity-notice:overdue-deadline|v-engine-issue-slots:wait-retains-slot)
    [[ -n $kit ]] || unknown "$row requires --kit with the enginefault-tagged Legion CLI"
    info=$(go version -m "$kit/legion") || unknown "could not read --kit Legion build settings"
    [[ $info =~ -tags=[^[:space:]]*enginefault ]] || unknown "$row requires a Legion CLI built with enginefault"
    rig "$case_name" "$row" "$source_root" "$kit" ;;
  v-blocker-cutover:blocker-edits|v-blocker-cutover:protected-delivery|v-unplanned-takeover:custody-race|v-engine-capacity-notice:dispatch-premise)
    case $row in
      blocker-edits) dispatch_case=eligibility ;;
      protected-delivery) dispatch_case=protected-delivery ;;
      custody-race) dispatch_case=unplanned-custody ;;
      dispatch-premise) dispatch_case=overdue-child-premise ;;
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
    [[ -z $kit ]] || unknown 'the cutover builds its test driver from --source; omit --kit'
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
  v-engine-capacity-notice:)
    unknown 'choose --row overdue-deadline for the daemon deadline and lost reply, or --row dispatch-premise for Dispatch authorization and replay' ;;
  v-engine-legacy-replacements:)
    unknown 'full legacy-replacements needs the old daemon fallback and mode/receipt fence; --row blocker-gap proves blocker-edit loss and recovery, --row committed-rank proves committed order' ;;
  *) printf 'Unknown row for %s: %s\n' "$case_name" "$row" >&2; exit 2 ;;
esac
