#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
control=''
control_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --control)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --control takes the name of the control patch to plant: no-look-id or route-ignores-look-id" >&2
        exit 2
      fi
      control=$2
      control_given=true
      shift 2
      ;;
    --control=*)
      control=${1#--control=}
      control_given=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control <name> alone" >&2
      exit 2
      ;;
  esac
done
if [ "$control_given" = true ]; then
  case "$control" in
    no-look-id | route-ignores-look-id) ;;
    '')
      echo "FAIL setup: --control was given an empty name; it takes the control patch to plant: no-look-id or route-ignores-look-id" >&2
      exit 2
      ;;
    *)
      echo "FAIL setup: unknown control '$control': this script plants no-look-id or route-ignores-look-id" >&2
      exit 2
      ;;
  esac
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestProductionCheckLookIDLive

control_file=''
control_what=''
control_failures=()
case "$control" in
  no-look-id)
    # Each step and each part reads the look id from a look's task before anything else the patch
    # could change, so each fails there.
    control_file=packages/daemon/internal/workflow/check.go
    control_what="the look's task gives no look id"
    no_look_id="the look's task gives no look id"
    control_failures=(
      "late turn|part 1 look-id|$no_look_id"
      "late turn|part 2 look-id|$no_look_id"
      "late turn|part 3 look-id|$no_look_id"
      "late turn|part 4 look-id|$no_look_id"
      "testing turn behind the close|look-id|$no_look_id"
      "ended look|look-id|$no_look_id"
      "task ends with its look|part 1 look-id|$no_look_id"
      "task ends with its look|part 2 look-id|$no_look_id"
      "task ends with its look|part 3 look-id|$no_look_id"
      "task ends with its look|part 4 look-id|$no_look_id"
      "task ends with its look|part 5 look-id|$no_look_id"
      "task ends with its look|part 6 look-id|$no_look_id"
      "task ends with its look|part 7 look-id|$no_look_id"
      "task ends with its look|part 8 look-id|$no_look_id"
      "task ends with its look|part 9 look-id|$no_look_id"
      "task ends with its look|part 10 look-id|$no_look_id"
      "task ends with its look|fresh session look-id|$no_look_id"
      "upgrade|part 1 look-id|$no_look_id"
      "upgrade|part 2 look-id|$no_look_id"
      "upgrade|part 3 look-id|$no_look_id"
      "upgrade|part 4 look-id|$no_look_id"
      "upgrade|part 5 look-id|$no_look_id"
      "upgrade|part 6 look-id|$no_look_id"
      "upgrade|part 7 look-id|$no_look_id"
      "upgrade|part 8 look-id|$no_look_id"
      "upgrade|part 9 look-id|$no_look_id"
      "upgrade|part 10 look-id|$no_look_id"
      "id hidden|ids|no task Envoy handed a role's session in the run gave a look id"
    )
    ;;
  route-ignores-look-id)
    # The steps whose report is held to its look id over the turn match. A report from a turn that
    # took no card of its look's task serves no look (CHECK_LOOK_NOT_SERVED); a claim left serving
    # look 1 has look 2's report taken for look 1, the pending already recorded
    # (HANDOFF_ALREADY_RECORDED); and a pass with a stale look id from the turn of the current
    # look's task is taken (200). Every other step reports from the turn that took its look's card,
    # or on a closed check, which the patch leaves as it was.
    control_file=packages/daemon/internal/api/handoff.go
    control_what="the completion route takes a report's look from the turn match and ignores its lookId"
    control_failures=(
      "late turn|part 1 report|409 HANDOFF_ALREADY_RECORDED"
      "late turn|part 3 report|409 CHECK_LOOK_NOT_SERVED"
      "testing turn behind the close|no-id-refusal|409 CHECK_LOOK_NOT_SERVED"
      "ended look|part 1 report|409 CHECK_LOOK_NOT_SERVED"
      "task ends with its look|part 1 report|409 CHECK_LOOK_NOT_SERVED"
      "upgrade|part 4 old-id-refused|= 200"
      "upgrade|part 7 replaced-id-refused|= 200"
      "upgrade|part 9 old-id-refused|= 200"
      "upgrade|part 10 report|409 CHECK_LOOK_NOT_SERVED"
    )
    ;;
esac

control_work=''
control_evidence=''

control_cleanup() {
  local status=$?
  [ -z "$control_work" ] || rm -rf "$control_work"
  run_verdict "$status" \
    "production check look id negative control: PASS in $((SECONDS - started))s (evidence: $control_evidence)" \
    "production check look id negative control: FAIL at $check after $((SECONDS - started))s (evidence: $control_evidence)"
}

failed_line() {
  grep -m1 -E "^FAIL $1 at " "$control_evidence/proof.log" || true
}

# assertion_line is the driver's t.Fatalf line of assertion inside step's own output, between its
# `== <step>` and `FAIL <step>` lines; for an assertion `part <n> <name>` or `fresh session <name>`
# of a step of parts, it is the line of <name> inside that part's own output, between its
# `-- <part>:` and `FAIL <part>` lines. Two steps, and two parts, can fail one assertion; for a
# label two parts share (the halves of part 6 of upgrade, of part 10 of task ends with its look),
# it is the line of the first.
assertion_line() {
  awk -v step="$1" -v assertion="$2" '
    BEGIN {
      part = ""; name = assertion
      if (match(assertion, /^(part [0-9]+|fresh session) /)) { part = substr(assertion, 1, RLENGTH - 1); name = substr(assertion, RLENGTH + 1) }
    }
    $0 == "== " step { inside = 1; in_part = 0; next }
    !inside { next }
    index($0, "FAIL " step " at ") == 1 { exit }
    part != "" && index($0, "-- " part ": ") == 1 { in_part = 1; next }
    part != "" && in_part && index($0, "FAIL " part " at ") == 1 { in_part = 0; next }
    $0 ~ /production_check_look_id_live_test\.go:[0-9]+: / {
      if ((part != "" && in_part && index($0, ": " name ": ")) || index($0, ": " assertion ": ")) { print; exit }
    }
  ' "$control_evidence/proof.log"
}

negative_control() {
  local patch_file status expected step assertion words line detail failed_at tool db_host
  started=$SECONDS
  control_evidence=${PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-production-check-look-id-control-evidence.XXXXXXXX")}
  mkdir -p "$control_evidence"
  trap control_cleanup EXIT
  transcript_to "$control_evidence/negative-control.log"

  begin control-tree
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in git tar patch sha256sum python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  # Only the direct control run needs checkout files outside the sealed test's inputs.
  # shellcheck source-path=SCRIPTDIR source=lib/copy-checkout.sh
  . "$root/scripts/e2e/lib/copy-checkout.sh"
  patch_file=$root/scripts/e2e/controls/production-check-look-id/$control.patch
  [ -f "$patch_file" ] || fail "the control patch $patch_file is missing from this checkout"
  control_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-production-check-look-id-control.XXXXXXXX")
  copy_checkout "$root" "$control_work" ||
    fail "could not copy this checkout into $control_work"
  patch --batch --forward --fuzz=0 -p1 -d "$control_work" <"$patch_file" ||
    fail "the control patch $control does not apply to this checkout"
  cp "$patch_file" "$control_evidence/control.patch"
  sha256sum "$patch_file" "$control_work/$control_file" >"$control_evidence/control-source.sha256"
  note "this checkout copied to $control_work, the control patch $control applied: $control_what"
  pass

  rm -f "$control_evidence/proof.log"
  set +e
  (
    set -e
    root=$control_work
    # Build from the patched tree, not a driver handed in for the unmodified checkout.
    unset LEGION_E2E_DRIVER LEGION_E2E_CHECKOUT_ROOT
    live_daemon_proof "production check look id with the control $control" production-check-look-id-control "$test_name" "$control_evidence"
  )
  status=$?
  set -e
  if [ "$status" -eq 2 ]; then
    check='control-run'
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run with the control $control planted passed every step, so this proof tells that mutant ($control_what) from this checkout in nothing"
  grep -q '^== id hidden$' "$control_evidence/proof.log" 2>/dev/null ||
    fail "the run with the control $control planted reached no last step: it failed before its proof; see $control_evidence/transcript.log"
  for expected in "${control_failures[@]}"; do
    IFS='|' read -r step assertion words <<<"$expected"
    line=$(failed_line "$step")
    [ -n "$line" ] || fail "$step passed with the control $control planted; it was to fail at $assertion"
    failed_at=${line#"FAIL $step at "}
    failed_at=${failed_at% (*}
    case ", $failed_at, " in
      *", $assertion, "*) ;;
      *) fail "$step failed with the control $control planted, but not at $assertion: $line" ;;
    esac
    detail=$(assertion_line "$step" "$assertion")
    case "$detail" in
      *"$words"*) ;;
      *) fail "$step failed with the control $control planted at $assertion, but not with \"$words\": ${detail:-no line of that assertion}" ;;
    esac
    note "$step: $assertion"
    note "  ${detail#"${detail%%[![:space:]]*}"}"
  done
  pass
  run_end
}

if [ -z "$control" ]; then
  live_daemon_proof 'production check look id' production-check-look-id "$test_name" \
    "${PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR:-}"
else
  negative_control
fi
