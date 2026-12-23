#!/usr/bin/env bash
# Proves that the daemon publishes a newer task while a real Oh My Pi pane's tool is running,
# that the pane takes the card at the next step of that same run, and that its terminal end
# retires the delivery. See docs/mid-turn-task.md for the evidence and the negative control.
# Needs go, git, jj, bash, tar, awk, python3, libpq, jq and bun with this checkout's node_modules.
# LEGION_OMP_PATH names the executable; LEGION_TEST_PG_DSN names loopback PostgreSQL with
# pgvector and database creation rights. MID_TURN_TASK_EVIDENCE_DIR is kept; if unset, the
# harness makes and prints a fresh directory. No model key is used.
# --control needs patch and applies the hold in a private copy, leaving the checkout intact.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestANewerTaskIsTakenAndSettledInTheRunningPaneLive
control_patch=scripts/e2e/controls/mid-turn-task/hold-while-working.patch
control_failure='FAIL published-during-tool: the newer task was queued but not published while the tool was running'

if [ $# -gt 1 ] || { [ $# -eq 1 ] && [ "$1" != --control ] && [ "$1" != --sibling-traffic ]; }; then
  refuse 'usage: bash scripts/e2e/mid-turn-task.sh [--control|--sibling-traffic]'
fi
[[ ${LEGION_OMP_PATH:-} == /* && -x $LEGION_OMP_PATH ]] ||
  refuse 'LEGION_OMP_PATH must name an absolute executable Oh My Pi path'
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
export LEGION_E2E_REPO_ROOT="$root"

negative_control() {
  local evidence_dir run_status
  # shellcheck source-path=SCRIPTDIR source=lib/copy-checkout.sh
  . "$root/scripts/e2e/lib/copy-checkout.sh"
  check='control prerequisites'
  require_test_pg_dsn git tar bun patch python3
  control_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-mid-turn-control.XXXXXXXX")
  trap 'rm -rf -- "$control_tree"' EXIT
  evidence_dir=${MID_TURN_TASK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-mid-turn-control-evidence.XXXXXXXX")}
  mkdir -p "$evidence_dir"
  evidence_dir=$(mktemp -d "$evidence_dir/hold-while-working.XXXXXXXX")
  check='control tree'
  copy_checkout "$root" "$control_tree"
  patch --batch --forward --fuzz=0 -p1 -d "$control_tree" < "$root/$control_patch"
  cp "$root/$control_patch" "$evidence_dir/"
  (cd "$control_tree" && bun install --frozen-lockfile --ignore-scripts) > "$evidence_dir/bun-install.log" 2>&1 ||
    fail "bun install failed in the copy; see $evidence_dir/bun-install.log"

  # The proof's EXIT trap and end mark apply in this subshell only.
  set +e
  (
    set -e
    root=$control_tree
    # Build from the patched tree, not a driver handed in for the unmodified checkout.
    unset LEGION_E2E_DRIVER LEGION_E2E_CHECKOUT_ROOT
    export LEGION_E2E_REPO_ROOT="$root"
    live_daemon_proof 'mid-turn task with the working-state hold' mid-turn-task-control "$test_name" "$evidence_dir"
  )
  run_status=$?
  set -e

  check='negative control'
  [ "$run_status" -ne 2 ] || exit 2
  if [ "$run_status" -ne 1 ] ||
    ! grep -q '^ok tool-running (' "$evidence_dir/proof.log" ||
    ! grep -Fxq "$control_failure" "$evidence_dir/proof.log" ||
    ! grep -Fq -- "--- FAIL: $test_name (" "$evidence_dir/proof.log"; then
    fail "the run did not fail at the working-state hold; see $evidence_dir"
  fi
  echo "mid-turn task negative control: PASS ($control_failure; evidence: $evidence_dir)"
}

case ${1:-} in
  --control) negative_control ;;
  --sibling-traffic)
    live_daemon_proof 'owed phase task during sibling traffic' mid-turn-task-sibling \
      TestAOwedPhaseTaskReachesItsWorkingPaneWhileItsSiblingKeepsReceivingEnvoyLive "${MID_TURN_TASK_EVIDENCE_DIR:-}"
    ;;
  *) live_daemon_proof 'mid-turn task' mid-turn-task "$test_name" "${MID_TURN_TASK_EVIDENCE_DIR:-}" ;;
esac
