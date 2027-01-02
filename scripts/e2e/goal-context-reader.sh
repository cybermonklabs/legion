#!/usr/bin/env bash
set -euo pipefail

control=
if (( $# != 0 )); then
  if (( $# != 2 )) || [[ $1 != --control ]]; then
    echo 'usage: goal-context-reader.sh [--control newest-spec|newest-plan|open-launch-worker|default-unlinks|ignore-run-end|ignore-merge]' >&2
    exit 2
  fi
  control=$2
  case $control in
    newest-spec) expected='approved spec v3 stays in force while v4 is draft' ;;
    newest-plan) expected='open tasks come from selected plan v7, not draft v8' ;;
    open-launch-worker|open-step-worker) expected='suspended reviewer on an open launch is not working' ;;
    default-unlinks) expected="default root preserves the child's requirement links" ;;
    ignore-run-end) expected="an open native task's run end is its newest movement" ;;
    ignore-merge) expected="an open native task's own merge is its newest movement" ;;
    *) echo "FAIL arguments: unknown goal context reader control: $control" >&2; exit 2 ;;
  esac
fi

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
check_jj
export LEGION_E2E_GOAL_READER_CONTROL="$control"
evidence=${GOAL_CONTEXT_READER_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-goal-context-reader-evidence.XXXXXXXX")}
if [[ -e "$evidence/proof.log" ]]; then
  echo "FAIL setup: $evidence already contains proof.log; use a new evidence directory" >&2
  exit 2
fi
run_reader() {
  live_daemon_proof 'goal context reader' goal-context-reader TestGoalContextReaderLive "$evidence"
}
if [[ -z "$control" ]]; then
  run_reader
else
  set +e
  (set -e; run_reader)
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
