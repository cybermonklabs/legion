#!/usr/bin/env bash
set -euo pipefail

parts=(
  task-form
)
part=${1:-}
if [[ $# -eq 1 && $part == --list-parts ]]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
if (($#)); then
  valid=false
  for known in "${parts[@]}"; do
    if [[ $part == "$known" ]]; then valid=true; break; fi
  done
  if [[ $# -ne 1 || $valid == false ]]; then
    printf 'usage: %s [--list-parts | part]; parts: %s\n' "$0" "${parts[*]}" >&2
    exit 2
  fi
fi
if [[ -n ${PARENT_WAITS_DECLARED_PARTS+set} && $PARENT_WAITS_DECLARED_PARTS != "${parts[*]}" ]]; then
  printf 'parent-waits.sh: Bazel declares the parts "%s" (PARENT_WAITS_PARTS in scripts/e2e/lib/proofs.bzl) and this script runs "%s": make the two lists the same\n' "$PARENT_WAITS_DECLARED_PARTS" "${parts[*]}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

finish() {
  local status=$?
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "parent waits e2e: PASS in $((SECONDS - parent_waits_started))s (evidence: $parent_waits_evidence)" \
    "parent waits e2e: FAIL at $check after $((SECONDS - parent_waits_started))s (evidence: $parent_waits_evidence)"
}

if [[ -z ${LEGION_E2E_PARENT_WAITS_SCRIPT:-} ]]; then
  if [[ -n ${TEST_SRCDIR:-} ]]; then
    export HOME="${TEST_TMPDIR:?}/home"
    mkdir -p "$HOME"
  fi
  parent_waits_evidence=${PARENT_WAITS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-evidence.XXXXXXXX")}
  parent_waits_started=$SECONDS
  mkdir -p "$parent_waits_evidence"
  parent_waits_evidence=$(cd "$parent_waits_evidence" && pwd -P)
  transcript_to "$parent_waits_evidence/transcript.log"

  trap finish EXIT

  begin prerequisites
  if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
    require_test_pg_dsn awk python3 bun
  else
    require_test_pg_dsn go awk python3 bun
  fi
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-driver.XXXXXXXX")
  require_nats_server
  export LEGION_E2E_NATS_BIN=$nats_bin
  pass
  begin driver
  if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
    parent_waits_driver=$(runfile "$LEGION_E2E_DRIVER")
    note "the caller built $parent_waits_driver with -tags e2e and handed it over; every fresh-broker run uses it"
  else
    parent_waits_driver=$work/parent-waits.test
    build_daemon_driver "$parent_waits_driver" || fail "the driver did not build"
    note "built $parent_waits_driver with -tags e2e; every fresh-broker run uses it"
  fi
  pass

  begin cases
  (
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE LEGION_E2E_CASE_RECEIPTS
    original_wrap=${GO_TEST_WRAP-unset}
    LEGION_E2E_PARENT_WAITS_SCRIPT="$root/scripts/e2e/parent-waits.sh" \
      LEGION_E2E_PARENT_WAITS_PART="$part" \
      LEGION_E2E_PARENT_WAITS_WRAP="$original_wrap" \
      LEGION_E2E_DRIVER="$parent_waits_driver" \
      PARENT_WAITS_EVIDENCE_DIR="$parent_waits_evidence" \
      GO_TEST_WRAP=0 "$parent_waits_driver" -test.count=1 -test.timeout=20m -test.v \
      -test.run '^TestParentWaitsTemplate$'
  ) 2>&1 | tee "$parent_waits_evidence/cases.log" ||
    fail "the template fixture or a case failed; see $parent_waits_evidence/cases.log"
  go_tests_passed "$parent_waits_evidence/cases.log" TestParentWaitsTemplate >/dev/null ||
    fail "the template fixture did not run; see $parent_waits_evidence/cases.log"
  pass
  run_end
  exit 0
fi

: "${LEGION_E2E_PARENT_WAITS_TEMPLATE:?the parent-waits fixture did not supply a template}"
parent_waits_evidence=${PARENT_WAITS_EVIDENCE_DIR:?}
parent_waits_driver=${LEGION_E2E_DRIVER:?}
if [[ ${LEGION_E2E_PARENT_WAITS_WRAP:?} == unset ]]; then
  unset GO_TEST_WRAP
else
  export GO_TEST_WRAP=$LEGION_E2E_PARENT_WAITS_WRAP
fi

parent_case() {
  local group=$1 step=$2 title=$3 slug=$4 test=$5 timeout=${6:-}
  [[ -z $part || $part == "$group" ]] || return 0
  begin "$step"
  (
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE
    # The task-form cases run Dispatch itself: testbuild builds it from this checkout, and the
    # composed rig keeps its captures beside the case's evidence. The rig prepares the daemon's
    # template in its own process (testdb refuses a process that both borrows and prepares one).
    unset LEGION_E2E_PARENT_WAITS_TEMPLATE
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_EVIDENCE="$parent_waits_evidence/$step"
    live_daemon_proof "parent waits $title" "$slug" "$test" \
      "$parent_waits_evidence/$step" "$timeout" "$parent_waits_driver"
  )
  pass
}

parent_case task-form task-form 'task form' parent-waits-task-form TestParentWaitsTaskFormLive 60m
