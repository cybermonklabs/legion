#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
say() { printf '%s\n' "$*"; }
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"

control=''
fixture=''
case $# in
  0) ;;
  2) if [ "$1" = --control ]; then control=$2; fi ;;
  # --fixture: the checkout is a fixture commit that already carries the control's one change
  # (mutate.py's, on the commit's parent); the proof runs on it as it is, with the same checks.
  3) if [ "$1" = --control ] && [ "$3" = --fixture ]; then control=$2 fixture=1; fi ;;
esac
if [ "$#" -ne 0 ]; then
  case "$control" in
    creation|close|own-level|inherited-level|title|rank|joining|leaving|deletion|unclaimed-role|unresponsive-holder|deletion-audience-after|copy-twice|no-name|no-change|ordinary-route|names-priority|no-kind) ;;
    *) say 'Usage: controller-feeds.sh [--control NAME [--fixture]]. See scripts/e2e/docs/controller-feeds.md for control names.' >&2; exit 2 ;;
  esac
fi

controller_rig_omp_binary
controller_rig_unset_session
unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
unset LEGION_E2E_LEGION_BINARY
export LIVE_RIG_SOURCE_REVISION
if [ -e "$root/.git" ]; then
  LIVE_RIG_SOURCE_REVISION=$(git -C "$root" rev-parse --verify HEAD)
fi
export LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout
# Task A's Dispatch reads ENVOY_CONTROLLER_FEED_RECEIPTS (natsgrant.Dispatch), a right envoy-infra-v10.130.0
# does not grant: render the grants from the checkout itself.
export LIVE_RIG_GRANTS=${LIVE_RIG_GRANTS:-checkout}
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
  say 'A negative control must build from its changed source, not a prebuilt bundle.' >&2
  exit 2
fi
if [ -z "$evidence_dir" ]; then
  evidence_dir=$(mktemp -d "${TMPDIR:-/tmp}/controller-feeds-$control-evidence.XXXXXXXX")
fi
mkdir -p "$evidence_dir"
evidence_dir=$(realpath "$evidence_dir")
if [ -e "$evidence_dir/proof.log" ] || [ -e "$evidence_dir/mutation.diff" ]; then
  say 'Use a new evidence directory for each negative control.' >&2
  exit 2
fi
status=0
if [ -n "$fixture" ]; then
  # The fixture must carry exactly the control's one edit: a commit that changes any other file, or
  # none, measures something else, so it gives no result (exit 2), not a control failure.
  want_path=$(python3 "$root/scripts/e2e/controller-feeds/mutate.py" --path "$control" "$root")
  changed=$(git -C "$root" diff --name-only HEAD^ HEAD)
  if [ "$changed" != "$want_path" ]; then
    say "could not apply control $control: fixture $(git -C "$root" rev-parse HEAD) changes [${changed//$'\n'/, }], want only $want_path" >&2
    exit 2
  fi
  git -C "$root" show --format='fixture %H %T parent %P' HEAD >"$evidence_dir/mutation.diff"
  env -u GOWORK -u LEGION_E2E_PREBUILT_ENVOY CONTROLLER_FEEDS_EVIDENCE_DIR="$evidence_dir" \
    bash "$root/scripts/e2e/controller-feeds.sh" 2>&1 |
    tee "$evidence_dir/control.log" || status=${PIPESTATUS[0]}
else
  kit=$(mktemp -d "${TMPDIR:-/tmp}/controller-feeds-control.XXXXXXXX")
  trap 'rm -rf -- "$kit"' EXIT
  say "scratch sources: $kit/source"
  controller_rig_scratch_copy "$kit/source"
  if ! python3 "$root/scripts/e2e/controller-feeds/mutate.py" "$kit/source" "$control" >"$evidence_dir/mutation.diff"; then
    say "could not apply control $control (evidence: $evidence_dir)" >&2
    exit 2
  fi
  (cd "$kit/source" && bun install --frozen-lockfile) >"$evidence_dir/install.log" 2>&1
  env -u GOWORK -u LEGION_E2E_PREBUILT_ENVOY \
    GIT_CEILING_DIRECTORIES="$kit" \
    LIVE_RIG_CHECKOUT_GIT="$root" CONTROLLER_FEEDS_EVIDENCE_DIR="$evidence_dir" \
    bash "$kit/source/scripts/e2e/controller-feeds.sh" 2>&1 |
    tee "$evidence_dir/control.log" || status=${PIPESTATUS[0]}
fi
case $control in
  deletion|deletion-audience-after) marker='feed deletion: FEEDA has 0 copies for priority retired-priority, want one' ;;
  inherited-level) marker='feed audience: FEEDA copy 4 \(inherited-level\) is feed [0-9]+ with changes .*' ;;
  unclaimed-role|unresponsive-holder) marker="feed delivery: FEEDA $control copy dispatch-[0-9]+ was not held for retry after an attempt" ;;
  copy-twice) marker='feed publication: FEEDA controller inbox contains 2 copies of dispatch-[0-9]+, want one: "Created FEEDA-[0-9]+: Publish the integration report"' ;;
  no-name) marker='feed content: FEEDA copy 1 is missing "FEEDA-[0-9]+:": "Created an issue"' ;;
  no-change) marker='feed content: FEEDA copy 1 is missing "Created": "FEEDA-[0-9]+: Publish the integration report"' ;;
  ordinary-route) marker='ordinary issue route: FEEDA also carried feed [0-9]+' ;;
  names-priority) marker='feed form: FEEDA copy 5 names priority "shared-priority": "A strategic priority shared-priority [^"]*"' ;;
  no-kind) marker='feed content: FEEDA copy 5 is missing "was renamed": "A strategic priority that FEEDA-[0-9]+ serves"' ;;
  *) marker="feed audience: FEEDA $control copy missing after [0-9]+: no rows in result set" ;;
esac
failure_line='^[[:space:]]+controller_inbound_live_feeds_test\.go:[0-9]+: '
if [ "$status" -ne 1 ] ||
  ! grep -q '^   the driver exited 1$' "$evidence_dir/transcript.log" ||
  ! grep -q '^ok teardown (' "$evidence_dir/transcript.log" ||
  ! grep -q '^controller feeds e2e: FAIL at proof ' "$evidence_dir/control.log" ||
  grep -q "the run's sweep of its own processes failed" "$evidence_dir/control.log" ||
  ! grep -q '^--- FAIL: TestControllerFeedsLive (' "$evidence_dir/proof.log" ||
  ! grep -E "$failure_line$marker\$" "$evidence_dir/proof.log"; then
  say "FAIL negative control $control: missing expected failure (evidence: $evidence_dir)" >&2
  exit 1
fi
if [ "$control" = deletion ] && ! grep -Eq "${failure_line}FEEDB: 4 controller feed messages started one turn each\$" "$evidence_dir/proof.log"; then
  say "FAIL negative control $control: the other project did not receive all of its copies (evidence: $evidence_dir)" >&2
  exit 1
fi
if [ "$control" = deletion-audience-after ] &&
  ! grep -Eq "${failure_line}feed deletion: FEEDB has 0 copies for priority retired-priority, want one\$" "$evidence_dir/proof.log"; then
  say "FAIL negative control $control: missing the second project's deleted-priority failure (evidence: $evidence_dir)" >&2
  exit 1
fi
say "controller feeds negative control $control: observed expected failure (evidence: $evidence_dir)"
