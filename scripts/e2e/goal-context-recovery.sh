#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
control=${GOAL_CONTEXT_CONTROL:-}
case $control in
  '') ;;
  off) expected='compact: goal context marker count = 0, want 1' ;;
  memo) expected='compact: goal context lacks "Approved spec version: 2"' ;;
  every-wake) expected='ordinary-wake: goal context marker count = 1, want 0' ;;
  *) echo 'FAIL setup: GOAL_CONTEXT_CONTROL must be off, memo or every-wake' >&2; exit 2 ;;
esac
case ${LEGION_OMP_PATH:-} in
  /*) [ -f "$LEGION_OMP_PATH" ] && [ -x "$LEGION_OMP_PATH" ] || {
    echo 'FAIL setup: LEGION_OMP_PATH must name an executable file' >&2
    exit 2
  } ;;
  *) echo 'FAIL setup: LEGION_OMP_PATH must be an absolute executable path' >&2; exit 2 ;;
esac
unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN OMP_SESSION_STORAGE
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pinned-listener.sh
. "$root/scripts/e2e/lib/pinned-listener.sh"
driver_pinned_listener=1
require_dispatch_cli
evidence=${GOAL_CONTEXT_RECOVERY_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-goal-context-recovery-evidence.XXXXXXXX")}
if [[ -e "$evidence/proof.log" ]]; then
  echo "FAIL setup: $evidence already contains proof.log; use a new evidence directory" >&2
  exit 2
fi

run_recovery() {
  live_daemon_proof 'goal context recovery' goal-context-recovery TestGoalContextRecoveryLive "$evidence"
}
if [[ -z "$control" ]]; then
  run_recovery
else
  set +e
  (set -e; run_recovery)
  status=$?
  set -e
  if [[ $status -eq 1 && -f "$evidence/proof.log" ]] && grep -Fq -- "$expected" "$evidence/proof.log"; then
    printf 'CONTROL %s: %s\n' "$control" "$expected" >&2
    exit 1
  fi
  printf 'FAIL control %s: expected the proof to fail with %s; got exit %s (evidence: %s)\n' \
    "$control" "$expected" "$status" "$evidence" >&2
  exit 2
fi
