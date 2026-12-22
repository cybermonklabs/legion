#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
say() { printf '%s\n' "$*"; }
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"

control=''
kind=''
if [ "$#" -eq 2 ] && [ "$1" = --control ]; then
  control=$2
  case "$control" in
    give-up) kind=intake-gave-up ;;
    watched-workflow) kind=workflow-run-failed ;;
    release-consent) kind=workspace-no-reader ;;
    issue-post) kind=workspace-no-reader ;;
    operator-route) kind=operator-route ;;
  esac
fi
if [ "$#" -ne 0 ] && [ -z "$kind" ]; then
  say 'Usage: operator-faults-rig.sh [--control give-up|watched-workflow|release-consent|issue-post|operator-route]' >&2
  exit 2
fi
if [ -z "${OPERATOR_FAULTS_PUBSUB_EMULATOR_HOST:-}" ]; then
  say 'Set OPERATOR_FAULTS_PUBSUB_EMULATOR_HOST to the Pub/Sub emulator loopback address and port.' >&2
  exit 2
fi

controller_rig_omp_binary
controller_rig_unset_session
unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
unset LIVE_RIG_PREBUILT LEGION_E2E_LEGION_BINARY LEGION_E2E_PREBUILT_ENVOY
export LIVE_RIG_SOURCE_REVISION
LIVE_RIG_SOURCE_REVISION=$(git -C "$root" rev-parse HEAD)
export LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout

results=${OPERATOR_FAULTS_EVIDENCE_DIR:-}
if [ -z "$results" ]; then
  results=$(mktemp -d "${TMPDIR:-/tmp}/operator-faults-evidence.XXXXXXXX")
fi
mkdir -p "$results"
results=$(realpath "$results")
if [ -e "$results/source.txt" ] || [ -e "$results/proof.log" ]; then
  say 'Use a new evidence directory for each run.' >&2
  exit 2
fi
printf 'source base: %s\ncommand: bash scripts/e2e/operator-faults-rig.sh%s\n' \
  "$LIVE_RIG_SOURCE_REVISION" "${control:+ --control $control}" >"$results/source.txt"

if [ -z "$control" ]; then
  export LEGION_E2E_OPERATOR_FAULTS_ROLE=live
  export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_CHECKOUT_ROOT="$root"
  # shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
  . "$root/scripts/e2e/lib/live-rig.sh"
  live_rig_proof 'operator faults' operator-faults '^TestOperatorFaultsLive$' "$results" pass standin
  grep -Fq 'operator role verification completed: projects=2 missing-deliveries=0' "$results/proof.log"
  exit
fi

kit=$(mktemp -d "${TMPDIR:-/tmp}/operator-faults-control.XXXXXXXX")
trap 'rm -rf -- "$kit"' EXIT

status=0
(
  controller_rig_scratch_copy "$kit/source" &&
    python3 "$root/scripts/e2e/operator-faults-rig/mutate.py" "$kit/source" "$control" >"$results/mutation.diff" &&
    (cd "$kit/source" && bun install --frozen-lockfile) >"$results/install.log" 2>&1 || exit 1
  root=$kit/source
  export LEGION_E2E_OPERATOR_FAULTS_ROLE=off
  if [ "$control" = operator-route ]; then
    LEGION_E2E_OPERATOR_FAULTS_ROLE=control
  fi
  export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_CHECKOUT_ROOT="$root"
  # shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
  . "$root/scripts/e2e/lib/live-rig.sh"
  live_rig_proof "operator faults $control execution" "operator-faults-$control" '^TestOperatorFaultsLive$' "$results" fail standin
) || status=$?

log=$results/proof.log
summary='missing-faults=2 missing-issue-posts=0'
public_marker="missing operator fault: OPPUBLIC $kind "
private_marker="missing operator fault: OPPRIVATE $kind "
missing_output="$kind fault"
if [ "$control" = issue-post ]; then
  summary='missing-faults=0 missing-issue-posts=2'
  public_marker='missing operator fault issue post: OPPUBLIC '
  private_marker='missing operator fault issue post: OPPRIVATE '
  missing_output='workspace-no-reader Dispatch message'
fi
if [ "$control" = operator-route ]; then
  summary='missing-faults=0 missing-issue-posts=0'
  public_marker='missing operator role delivery: OPPUBLIC '
  private_marker='missing operator role delivery: OPPRIVATE '
  missing_output='operator role deliveries'
  if ! grep -Fq 'operator role verification completed: projects=2 missing-deliveries=6' "$log"; then
    say 'The operator route control did not lose all three deliveries on both projects.' >&2
    exit 1
  fi
fi

control_verdict() {
  printf '%s\n' "$1" >"$results/control-verdict.txt"
  say "$1"
}

if [ "$status" -ne 0 ] || [ ! -s "$log" ] ||
   ! grep -Eq '^--- FAIL: TestOperatorFaultsLive \(' "$log" ||
   ! grep -Fxq 'FAIL' "$log" ||
   ! grep -Fq "operator fault verification completed: projects=2 $summary" "$log" ||
   ! grep -Fq "$public_marker" "$log" ||
   ! grep -Fq "$private_marker" "$log"; then
  control_verdict "FAIL negative control $control: expected only a missing $missing_output in each project (evidence: $results)" >&2
  exit 1
fi
control_verdict "PASS negative control $control: each project lacked its $missing_output (evidence: $results)"
