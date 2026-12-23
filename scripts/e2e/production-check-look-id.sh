#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --base-commit takes the commit the negative control's tree is taken from" >&2
        exit 2
      fi
      base_commit=$2
      base_given=true
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      base_given=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --base-commit <rev> alone" >&2
      exit 2
      ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "FAIL setup: --base-commit was given an empty commit; it takes the commit the negative control's tree is taken from" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestProductionCheckLookIDLive
driver_file=packages/daemon/internal/daemon/production_check_look_id_live_test.go

base_failures=(
  'late turn|part 1 report|409 HANDOFF_ALREADY_RECORDED'
  'late turn|part 3 report|409 CHECK_LOOK_NOT_SERVED'
  'testing turn behind the close|no-id-refusal|409 CHECK_LOOK_NOT_SERVED'
  'ended look|part 1 report|409 CHECK_LOOK_NOT_SERVED'
  'task ends with its look|part 2 next-look|a delivery is already pending'
  'task ends with its look|part 3 next-look|a delivery is already pending'
  'task ends with its look|part 4 next-look|a delivery is already pending'
  'upgrade|part 1 seeded-text|reached the connection of the tester'
  'upgrade|part 2 seeded-text|reached the connection of the tester'
  'upgrade|part 3 seeded-text|reached the connection of the tester'
  'upgrade|part 5 seeded-text|reached the connection of the tester'
  'upgrade|part 6 older-row-after seeded-text|reached the connection of the tester'
  'upgrade|part 6 older-row-first seeded-text|reached the connection of the tester'
  'upgrade|part 8 seeded-text|reached the connection of the tester'
)

base_work=''
base_evidence=''

control_cleanup() {
  local status=$?
  [ -z "$base_work" ] || rm -rf "$base_work"
  run_verdict "$status" \
    "production check look id negative control: PASS in $((SECONDS - started))s (evidence: $base_evidence)" \
    "production check look id negative control: FAIL at $check after $((SECONDS - started))s (evidence: $base_evidence)"
}

failed_line() {
  grep -m1 -E "^FAIL $1 at " "$base_evidence/proof.log" || true
}

assertion_line() {
  awk -v step="$1" -v assertion="$2" '
    BEGIN {
      part = ""; name = assertion
      if (match(assertion, /^part [0-9]+ /)) { part = substr(assertion, 1, RLENGTH - 1); name = substr(assertion, RLENGTH + 1) }
    }
    $0 == "== " step { inside = 1; in_part = 0; next }
    !inside { next }
    index($0, "FAIL " step " at ") == 1 { exit }
    part != "" && index($0, "-- " part ": ") == 1 { in_part = 1; next }
    part != "" && in_part && index($0, "FAIL " part " at ") == 1 { in_part = 0; next }
    $0 ~ /production_check_look_id_live_test\.go:[0-9]+: / {
      if ((part != "" && in_part && index($0, ": " name ": ")) || index($0, ": " assertion ": ")) { print; exit }
    }
  ' "$base_evidence/proof.log"
}

negative_control() {
  local base_sha status expected step assertion refusal line detail failed_at tool db_host
  started=$SECONDS
  base_evidence=${PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-production-check-look-id-base-evidence.XXXXXXXX")}
  mkdir -p "$base_evidence"
  trap control_cleanup EXIT
  transcript_to "$base_evidence/negative-control.log"

  begin base-tree
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in git tar python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    refuse "--base-commit '$base_commit' names no commit of this repository"
  base_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-production-check-look-id-base.XXXXXXXX")
  git -C "$root" archive "$base_sha" | tar -x -C "$base_work" ||
    fail "could not take the tree of $base_sha"
  cp "$root/$driver_file" "$base_work/$driver_file" ||
    fail "could not lay $driver_file over the tree of $base_sha"
  note "the tree of $base_sha in $base_work, with this checkout's $driver_file laid over it"
  pass

  rm -f "$base_evidence/proof.log"
  set +e
  (
    set -e
    root=$base_work
    export PRODUCTION_CHECK_LOOK_ID_BASE=1
    live_daemon_proof "production check look id at ${base_sha:0:12}" production-check-look-id-base "$test_name" "$base_evidence"
  )
  status=$?
  set -e
  if [ "$status" -eq 2 ]; then
    check=base-run
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run over $base_sha passed every step, so this proof tells it from this checkout in nothing"
  grep -q '^== id hidden$' "$base_evidence/proof.log" 2>/dev/null ||
    fail "the run over $base_sha reached no last step: it failed before its proof; see $base_evidence/transcript.log"
  for expected in "${base_failures[@]}"; do
    IFS='|' read -r step assertion refusal <<<"$expected"
    line=$(failed_line "$step")
    [ -n "$line" ] || fail "$step passed over $base_sha; it was to fail at $assertion"
    failed_at=${line#"FAIL $step at "}
    failed_at=${failed_at% (*}
    case ", $failed_at, " in
      *", $assertion, "*) ;;
      *) fail "$step failed over $base_sha elsewhere than at $assertion: $line" ;;
    esac
    detail=$(assertion_line "$step" "$assertion")
    case "$detail" in
      *"$refusal"*) ;;
      *) fail "$step failed over $base_sha at $assertion, but not with $refusal: ${detail:-no line of that assertion}" ;;
    esac
    note "$line"
    note "  ${detail#"${detail%%[![:space:]]*}"}"
  done
  line=$(awk '$0 == "== late turn" { inside = 1; next } inside && /^(ok|FAIL) part 4 / { print; exit }' "$base_evidence/proof.log")
  note "as it came: late turn ${line:-ran no part 4}"
  line=$(grep -m1 -E '^(ok|FAIL) id hidden |^ *--- SKIP: TestProductionCheckLookIDLive/id_hidden ' "$base_evidence/proof.log" || true)
  line=${line#"${line%%[![:space:]]*}"}
  note "as it came: ${line:-no outcome for id hidden}"
  pass
  run_end
}

if [ -z "$base_commit" ]; then
  live_daemon_proof 'production check look id' production-check-look-id "$test_name" \
    "${PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR:-}"
else
  negative_control
fi
