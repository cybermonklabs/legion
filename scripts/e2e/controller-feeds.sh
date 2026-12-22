#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
say() { printf '%s\n' "$*"; }
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"

control=''
case $# in
  0) ;;
  2) if [ "$1" = --control ]; then control=$2; fi ;;
esac
if [ "$#" -ne 0 ]; then
  case "$control" in
    no-role|post-delete|ordinary-route) ;;
    *) say 'Usage: controller-feeds.sh [--control no-role|post-delete|ordinary-route]' >&2; exit 2 ;;
  esac
fi

controller_rig_omp_binary
controller_rig_unset_session
unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
unset LEGION_E2E_LEGION_BINARY
export LIVE_RIG_SOURCE_REVISION
LIVE_RIG_SOURCE_REVISION=$(git -C "$root" rev-parse HEAD)
export LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout
export CONTROLLER_INBOUND_SESSION_LIVE_WINDOW=2m

evidence_dir=${CONTROLLER_FEEDS_EVIDENCE_DIR:-}
if [ -z "$control" ]; then
  export LEGION_E2E_REPO_ROOT="$root"
  export LEGION_E2E_CHECKOUT_ROOT="$root"
  # shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
  . "$root/scripts/e2e/lib/live-rig.sh"
  live_rig_proof 'controller feeds' controller-feeds '^TestControllerFeedsLive$' "$evidence_dir" pass standin
  exit
fi

if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
  say 'A negative control must build Dispatch from its changed source, not a prebuilt bundle.' >&2
  exit 2
fi
if [ -z "$evidence_dir" ]; then
  evidence_dir=$(mktemp -d "${TMPDIR:-/tmp}/controller-feeds-$control-evidence.XXXXXXXX")
fi
mkdir -p "$evidence_dir"
evidence_dir=$(realpath "$evidence_dir")
if [ -e "$evidence_dir/proof.log" ]; then
  say 'Use a new evidence directory for each negative control.' >&2
  exit 2
fi
kit=$(mktemp -d "${TMPDIR:-/tmp}/controller-feeds-control.XXXXXXXX")
trap 'rm -rf -- "$kit"' EXIT
controller_rig_scratch_copy "$kit/source"
python3 "$root/scripts/e2e/controller-feeds/mutate.py" "$kit/source" "$control" >"$evidence_dir/mutation.diff"
(cd "$kit/source" && bun install --frozen-lockfile) >"$evidence_dir/install.log" 2>&1

status=0
(
  root=$kit/source
  export LEGION_E2E_REPO_ROOT="$root"
  export LEGION_E2E_CHECKOUT_ROOT="$root"
  # shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
  . "$root/scripts/e2e/lib/live-rig.sh"
  live_rig_proof "controller feeds $control" "controller-feeds-$control" '^TestControllerFeedsLive$' "$evidence_dir" pass standin
) || status=$?
case $control in
  no-role) marker='feed delivery: .* controller received no card or turn for dispatch-' ;;
  post-delete) marker='feed audience: FEEDA has 5 copies, want 6:' ;;
  ordinary-route) marker='ordinary issue route: FEEDA also carried feed ' ;;
esac
if [ "$status" -eq 0 ] || ! grep -Eq "$marker" "$evidence_dir/proof.log"; then
  say "FAIL negative control $control: missing expected failure (evidence: $evidence_dir)" >&2
  exit 1
fi
if [ "$control" = post-delete ] && ! grep -q 'feed audience: FEEDB has 2 copies, want 3:' "$evidence_dir/proof.log"; then
  say "FAIL negative control $control: missing the second project's deleted-priority failure (evidence: $evidence_dir)" >&2
  exit 1
fi
say "controller feeds negative control $control: observed expected failure (evidence: $evidence_dir)"
