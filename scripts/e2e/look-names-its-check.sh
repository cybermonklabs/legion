#!/usr/bin/env bash
# A production check's looks, reported through the plugin's executePhaseOp and real daemon client,
# up to the close of the check and of its issue. The Go driver, TestLookNamesItsCheckLive
# (packages/daemon/internal/daemon/look_names_its_check_live_test.go), boots the whole daemon over
# a Dispatch this checkout builds, on databases of the caller's PostgreSQL server and a nats-server
# of its own. It walks one issue to its merge under production_check: tester, and takes look 1 in
# the tester's session. It runs these checks:
#   state-lists-the-open-check: legion state --json lists the open look in productionChecks.
#   control-client-look-unnamed: a report without check_opened_at gets 409
#     CHECK_LOOK_NOT_SERVED; legion state --json still shows look 1 open.
#   client-look-named: the opening time and the look id come from the task the fake runtime
#     received. A pending carrying that check_opened_at, that look_id and wake_at answers {},
#     and legion state --json shows the check still open, lookOpen false, and nextWakeAt equal
#     to the time the report named.
#   next-look-of-the-same-check: the tester ends look 1's turn, and the daemon suspends its claim.
#     The driver brings the wake due (the clock, below). Look 2 resumes the tester's own session.
#     Its task names look 1's check_opened_at and a look id that is not look 1's, and
#     legion state --json shows look 2 open on that check.
#   next-look-reports-pass: a pass carrying that check_opened_at and look 2's look_id answers {}.
#   check-recorded-and-issue-done: the close wait. Within 2 minutes the daemon's record of the
#     check reads it closed as recorded on look 2, and legion state --json shows the issue done
#     with no open check.
#
# The clock: look 1's pending names a wake 10 minutes out. The daemon keeps that time, since it is
# more than the one-minute floor ahead (workflow.CheckWakeFloor), and queues a check_wake row due
# then. The driver does not wait 10 minutes. It sets that row's next_at to now(), as the driver of
# production-check-look-id.sh does (wakeComesDue), and the outbox runs the row at its next periodic
# sweep of its lanes, at the daemon's default period (outboxLease), since the driver names none.
# The row starts the next look when it runs: the daemon fences the row on the wake the check
# records, not on the time (workflow's checkWakeDue).
#
# The control is the same driver with look 2's pass not sent. This script runs it after the proof,
# with LOOK_NAMES_ITS_CHECK_CONTROL=pass-not-sent, the one value the driver takes. The driver then
# runs no next-look-reports-pass and prints a note `control pass-not-sent: …` in its place. The
# control bites only when that run fails at check-recorded-and-issue-done, on the close wait's own
# failure line, with the check's record still open (outcome "") and the issue in verifying, and
# only when each check before it passed. A pass, a setup or build failure, a failure in an earlier
# check, a driver that printed no note of the control, and a failure of the close wait in other
# words are each no control, and fail the run. The control run's own lines end with FAIL, as a run
# whose driver fails does. The control check below them reads that run's driver output.
#
# Run on Linux with go, git, jj, bun after bun install, awk, python3 and a loopback
# LEGION_TEST_PG_DSN: bash scripts/e2e/look-names-its-check.sh.
# LOOK_NAMES_ITS_CHECK_CONTROL is this script's input to the driver: a caller that sets it is
# refused with exit 2. The script builds the driver once (build_daemon_driver) and prepares one
# nats-server (require_nats_server): LEGION_E2E_NATS_BIN's, or the pinned one installed into the
# build's own directory. It hands that driver and that nats-server to both runs, each made by
# lib/live-daemon-proof.sh in a subshell of its own, which starts a server of its own from it.
# LOOK_NAMES_ITS_CHECK_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is
# unset, kept and printed) keeps this script's transcript and, in fresh proof.* and control.*
# directories, each run's transcript, nats-server log, daemon log and driver output (proof.log).
# The last line is `a look names its check e2e: PASS in <n>s, its control bites (evidence: <dir>)`
# with exit 0, or `… FAIL at <check> …`. Exit 2 is an input of the caller's that a check refuses;
# exit 1 is every other failure.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
command -v bun >/dev/null || { echo 'FAIL prerequisites: bun is not on PATH' >&2; exit 1; }
[ -d "$root/node_modules" ] || { echo 'FAIL prerequisites: run bun install at the checkout root' >&2; exit 1; }
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestLookNamesItsCheckLive
# The control's value of LOOK_NAMES_ITS_CHECK_CONTROL, the checks that pass before its close wait,
# the check it leaves out, and the check it must fail at.
control_value='pass-not-sent'
control_passed=('state-lists-the-open-check' 'control-client-look-unnamed' 'client-look-named' 'next-look-of-the-same-check')
pass_check='next-look-reports-pass'
control_check='check-recorded-and-issue-done'
# The close wait's failure line, as an extended regular expression: the driver's t.Fatalf when the
# check stays open with no outcome and the issue stays in verifying. The control bites on these
# words alone.
control_failure='^look_names_its_check_live_test\.go:[0-9]+: the close wait gave up after [^ ]+: the record of the check opened at [^ ]+ reads outcome "" on look 2 \(look open (true|false)\), and legion state --json shows [^ ]+ in verifying with check '

# The run's own state, which finish reads from the EXIT trap.
look_evidence=${LOOK_NAMES_ITS_CHECK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-look-names-its-check-evidence.XXXXXXXX")}
built=''
control_said=''
look_started=$SECONDS

# finish removes the directory of the driver build by its exact path, and prints the run's last
# line through run_verdict (lib/run-verdict.sh): PASS needs status 0 and the script's run_end, its
# last statement, so a run a signal ended reads FAIL at the check it stopped in.
finish() {
  local status=$?
  [ -z "$built" ] || rm -rf "$built"
  run_verdict "$status" \
    "a look names its check e2e: PASS in $((SECONDS - look_started))s, its control bites (evidence: $look_evidence)" \
    "a look names its check e2e: FAIL at $check after $((SECONDS - look_started))s (evidence: $look_evidence)"
}

# control_verdict PROOF STATUS judges the control run from its driver output PROOF and its status
# STATUS. It sets control_said to what that run showed, and answers 0 only when the control bites:
# the run failed, each check of control_passed passed, the driver printed the control's note and
# ran no pass_check, its first FAIL line is control_check's, and that check's own failure line is
# the close wait's (control_failure). Every other ending is no control, and control_said says which.
control_verdict() {
  local proof=$1 status=$2 step missing='' failure detail
  for step in "${control_passed[@]}"; do
    if ! grep -q "^ok $step (" "$proof" 2>/dev/null; then
      missing=$step
      break
    fi
  done
  failure=$(grep -m1 '^FAIL ' "$proof" 2>/dev/null || true)
  # The failure's own sentence is the driver's t.Fatalf line inside the check's output, between
  # its `== <check>` and `FAIL <check>` lines.
  detail=$(awk -v check="$control_check" '
    $0 == "== " check { inside = 1; next }
    inside && index($0, "FAIL " check " (") == 1 { exit }
    inside && $0 ~ /look_names_its_check_live_test\.go:[0-9]+: / { print; exit }
  ' "$proof" 2>/dev/null || true)
  detail=${detail#"${detail%%[![:space:]]*}"}
  if [ "$status" -eq 0 ]; then
    control_said="no control: the driver passed with no pass sent on look 2"
  elif [ ! -s "$proof" ]; then
    control_said="no control: the control run failed (status $status) before its driver ran"
  elif [ -n "$missing" ]; then
    control_said="no control: $missing did not pass, so the control run stopped before the close wait${failure:+: $failure}"
  elif ! grep -q "^   control $control_value: " "$proof"; then
    control_said="no control: the driver printed no note of the control $control_value, so it did not read LOOK_NAMES_ITS_CHECK_CONTROL"
  elif grep -qx "== $pass_check" "$proof"; then
    control_said="no control: the driver ran $pass_check, so it sent the pass"
  elif [ -z "$failure" ]; then
    control_said="no control: the driver ended (status $status) with no FAIL line naming a check, a killed or timed-out run"
  elif [[ "$failure" != "FAIL $control_check ("* ]]; then
    control_said="no control: the control run failed somewhere other than $control_check: $failure"
  elif ! [[ "$detail" =~ $control_failure ]]; then
    control_said="no control: $control_check failed, but not on its close wait with the check still open and the issue in verifying: ${detail:-the driver printed no failure line}"
  else
    control_said=$detail
    return 0
  fi
  return 1
}

mkdir -p "$look_evidence"
trap finish EXIT
transcript_to "$look_evidence/transcript.log"

begin prerequisites
[ -z "${LOOK_NAMES_ITS_CHECK_CONTROL+set}" ] ||
  refuse "LOOK_NAMES_ITS_CHECK_CONTROL is set: this script sets it for its control run alone, so unset it"
require_test_pg_dsn go awk python3
pass

begin build
built=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-look-names-its-check-driver.XXXXXXXX")
# The pinned nats-server goes into this directory's bin, which finish removes with the driver.
work=$built require_nats_server
export LEGION_E2E_NATS_BIN=$nats_bin
look_driver=$built/look-names-its-check.test
build_daemon_driver "$look_driver" || fail "the driver did not build"
note "built $(basename "$look_driver") from $root/packages/daemon with -tags e2e; the proof and its control both run it"
pass

# Each run is lib/live-daemon-proof.sh's, in a subshell of its own so that its failure is this
# script's to read rather than its exit, with its evidence in a fresh directory, so no proof.log an
# earlier run left there is read as this run's. The lib names its checks in the subshell alone, so
# this script names the check for the last line of a run that ends in it.
proof_dir=$(mktemp -d "$look_evidence/proof.XXXXXX")
check=proof
set +e
(
  set -e
  live_daemon_proof 'a look names its check' look-names-its-check "$test_name" "$proof_dir" '' "$look_driver"
)
proof_status=$?
set -e
# The lib's refusal of an input of the caller's is this script's, with its status.
[ "$proof_status" -ne 2 ] || exit 2
[ "$proof_status" -eq 0 ] ||
  fail "the proof failed (status $proof_status); its FAIL line is above, and $proof_dir keeps its transcript and the driver's output"

control_dir=$(mktemp -d "$look_evidence/control.XXXXXX")
check=control-run
set +e
(
  set -e
  export LOOK_NAMES_ITS_CHECK_CONTROL=$control_value
  live_daemon_proof "a look names its check, control $control_value" look-names-its-check-control "$test_name" "$control_dir" '' "$look_driver"
)
control_status=$?
set -e
[ "$control_status" -ne 2 ] || exit 2

begin control
control_verdict "$control_dir/proof.log" "$control_status" ||
  fail "$control_said ($control_dir keeps the control run's transcript and the driver's output)"
note "with no pass sent on look 2, the control run failed at $control_check, on its close wait:"
note "$control_said"
pass
run_end
