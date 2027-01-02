#!/usr/bin/env bash
set -euo pipefail

case_matrix=(
  'released-and-closed|startup-catch-up|startup catch-up|parent-waits-startup-catch-up|TestParentStartupCatchUpOnce|50s'
  'released-and-closed|released-child|released child|parent-waits|TestParentWaitsLive|50s'
  'released-and-closed|closed-root-child|closed root child|parent-waits-root-child|TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive|50s'
  'no-child-input|no-child-input|no child input|parent-waits-no-input|TestParentWaitsWithoutAChildInputLive|50s'
  'older-wire|positional-plan|positional plan|parent-waits-older-wire|TestParentWaitsOnTheOlderWireLive|50s'
  'held-boot|equal-sequence-todo|equal sequence todo|parent-waits-equal-todo|TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive|50s'
  'stream-orders|stream-orders|stream orders|parent-waits-stream-orders|TestTheParentsWorkThroughEachStreamOrderOfItsChildsCloseLive|50s'
  'restart-orders|restart-orders|restart orders|parent-waits-restart-orders|TestTheParentsWorkThroughARestartAroundItsChildsCloseLive|50s'
  'listing-orders|listing-orders|listing orders|parent-waits-listing-orders|TestTheParentsWorkThroughABootListingAroundItsChildsCloseLive|50s'
)
part=${1:-}
selected_case=${2-}
case_valid=false
parts=()
declare -A seen_parts=()
for row in "${case_matrix[@]}"; do
  IFS='|' read -r group _ _ _ test _ <<<"$row"
  if [[ $group == "$part" && $test == "$selected_case" ]]; then
    case_valid=true
  fi
  if [[ ! ${seen_parts[$group]+set} ]]; then
    seen_parts[$group]=1
    parts+=("$group")
  fi
done
if [[ $# -eq 1 && $part == --list-parts ]]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
if (($#)); then
  valid=false
  for known in "${parts[@]}"; do
    if [[ $part == "$known" ]]; then valid=true; break; fi
  done
  if [[ $# -gt 2 || $valid == false || ( $# -eq 2 && -z $selected_case ) || ( -n $selected_case && $case_valid == false ) ]]; then
    printf 'usage: %s [--list-parts | part [case]]; parts: %s\n' "$0" "${parts[*]}" >&2
    exit 2
  fi
fi
if [[ -n ${PARENT_WAITS_DECLARED_PARTS+set} && $PARENT_WAITS_DECLARED_PARTS != "${parts[*]}" ]]; then
  printf 'parent-waits.sh: Bazel declares the parts "%s" (PARENT_WAITS_PARTS in scripts/e2e/lib/proofs.bzl) and this script runs "%s": make the two lists the same\n' "$PARENT_WAITS_DECLARED_PARTS" "${parts[*]}" >&2
  exit 2
fi

for_selected_case() {
  local visit=$1 row group step title slug test timeout
  for row in "${case_matrix[@]}"; do
    IFS='|' read -r group step title slug test timeout <<<"$row"
    if [[ ( -z $part || $part == "$group" ) && ( -z $selected_case || $selected_case == "$test" ) ]]; then
      "$visit" "$step" "$title" "$slug" "$test" "$timeout"
    fi
  done
}

case_name() { printf '%s\n' "$4"; }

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
    require_test_pg_dsn awk python3
  else
    require_test_pg_dsn go awk python3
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
  reports=
  if [[ -n ${XML_OUTPUT_FILE:-} ]]; then
    case ${GO_TEST_WRAP-} in
      0|f|F|false|False|FALSE) ;;
      *)
        reports=$(cd "$work" && pwd -P)/reports
        mkdir "$reports"
        # A child that never starts must still be required in the report.
        for_selected_case case_name >"$reports/cases.txt"
        ;;
    esac
  fi
  case_status=0
  (
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE
    env LEGION_E2E_PARENT_WAITS_SCRIPT="$root/scripts/e2e/parent-waits.sh" \
      LEGION_E2E_PARENT_WAITS_PART="$part" \
      LEGION_E2E_PARENT_WAITS_CASE="$selected_case" \
      LEGION_E2E_PARENT_WAITS_WRAP_SET="${GO_TEST_WRAP+x}" \
      LEGION_E2E_PARENT_WAITS_WRAP="${GO_TEST_WRAP-}" \
      LEGION_E2E_PARENT_WAITS_REPORTS="$reports" \
      LEGION_E2E_DRIVER="$parent_waits_driver" \
      PARENT_WAITS_EVIDENCE_DIR="$parent_waits_evidence" \
      GO_TEST_WRAP=0 "$parent_waits_driver" -test.count=1 -test.timeout=20m -test.v \
      -test.run '^TestParentWaitsTemplate$'
  ) 2>&1 | tee "$parent_waits_evidence/cases.log" || case_status=$?
  if [[ -n $reports ]]; then
    report_status=0
    python3 "$root/scripts/e2e/lib/driver-junit.py" "$reports" "$XML_OUTPUT_FILE" "$case_status" ||
      report_status=$?
    if ((case_status == 0)); then
      case_status=$report_status
    fi
  fi
  if ((case_status)); then
    printf 'FAIL %s: the template fixture, a case, or the report failed; see %s/cases.log\n' \
      "$check" "$parent_waits_evidence" >&2
    exit "$case_status"
  fi
  go_tests_passed "$parent_waits_evidence/cases.log" TestParentWaitsTemplate >/dev/null ||
    fail "the template fixture did not run; see $parent_waits_evidence/cases.log"
  pass
  run_end
  exit 0
fi

: "${LEGION_E2E_PARENT_WAITS_TEMPLATE:?the parent-waits fixture did not supply a template}"
parent_waits_evidence=${PARENT_WAITS_EVIDENCE_DIR:?}
parent_waits_driver=${LEGION_E2E_DRIVER:?}
if [[ -n ${LEGION_E2E_PARENT_WAITS_WRAP_SET:-} ]]; then
  export GO_TEST_WRAP=${LEGION_E2E_PARENT_WAITS_WRAP?}
else
  unset GO_TEST_WRAP
fi

parent_case() {
  local step=$1 title=$2 slug=$3 test=$4 timeout=$5
  begin "$step"
  (
    unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX TEST_SHARD_STATUS_FILE
    if [[ -n ${LEGION_E2E_PARENT_WAITS_REPORTS:-} ]]; then
      export XML_OUTPUT_FILE="$LEGION_E2E_PARENT_WAITS_REPORTS/$test.xml"
    fi
    live_daemon_proof "parent waits $title" "$slug" "$test" \
      "$parent_waits_evidence/$step" "$timeout" "$parent_waits_driver"
  )
  pass
}

for_selected_case parent_case
