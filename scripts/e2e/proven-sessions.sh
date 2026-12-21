#!/usr/bin/env bash
# The live proof that a Legion project's proven sessions hold end to end: the daemon publishes its
# role holders on a credential that proves its session, and Dispatch, with the project's
# proven-sessions setting on, takes a managing architect's child todo on that proof and refuses a
# forged architect's. The driver (packages/daemon/internal/daemon/proven_sessions_live_test.go,
# which this script builds with `-tags e2e`, running the checks of
# proven_sessions_scratch_dispatch_test.go's provenSessionsRun) builds and starts the real Dispatch
# server from this checkout's packages/envoy on a database of its own, lists the run's project in
# Dispatch's parent-status rule (DISPATCH_PARENT_STATUS_RULE_PROJECTS), turns the project's proven
# sessions on, and boots the whole daemon on dispatch_token_broker with dispatch_url at it over one
# Legion root, whose architect the driver registers. The daemon trades its identity at the test
# broker for a token of legion-daemon:<PROJECT>, and the broker mints each session's own token as a
# pod's exchange mints its role's. Each check prints `== <name>`, what it observed, and
# `ok <name> (<s>s)` or `FAIL <name>: <why>`; every check runs whatever the one before answered:
#   - proven-sessions-setting: GET /api/v1/projects lists the project with proven_sessions as the
#     run set it;
#   - daemon-role-holders-carry-the-proof: the root's issue.role_holders_changed that names the
#     architect's session is written by session legion-daemon:<PROJECT>, proven;
#   - managing-architect-todo-taken: the architect, on a token of its own session, sets a new child
#     of the root to todo, and Dispatch takes it and records the architect, proven;
#   - forged-role-holders-refused: the shared agent token, naming the daemon's session, publishes
#     the root's role holders with a session the daemon never gave a role among its architects, and
#     Dispatch refuses it 403 ROLE_HOLDER_NOT_PROVEN and stores none of it;
#   - forged-architect-todo-refused: that session, on a token of its own, sets another new child to
#     todo, and Dispatch refuses it 403 STATUS_WRITE_NOT_PERMITTED and leaves the child in triage;
#   - named-architect-without-proof-refused: the shared agent token, naming the real architect in
#     its body, sets a third new child to todo, and Dispatch refuses it 403
#     STATUS_WRITE_NOT_PERMITTED whatever the setting.
# The control runs first, as a whole run of its own with its own broker: the same run with the
# project's proven sessions off. There Dispatch takes the forged role holders and then the forged
# architect's todo, so that run must end `FAIL at proof` with exactly forged-role-holders-refused
# and forged-architect-todo-refused failed, each on `Dispatch took the forged write`, and every
# other check ok. A control that ends any other way fails the script at `control`, before the
# proof's own run starts. Both runs take one driver binary and one nats-server, built once.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/proven-sessions.sh [--control]
# --control runs the control alone, which ends FAIL by design. The script takes no other argument,
# and refuses one with exit 2. LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon
# migrates and runs on; the driver also creates Dispatch's database on the same server (its role
# must be allowed to create and drop databases, and the server must offer the pgvector extension,
# which Dispatch's migrations create) and drops it on exit. That server must be this machine's:
# prerequisites reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host
# that is not 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything. This
# script starts no database. Each run's broker is its own: a nats-server from LEGION_E2E_NATS_BIN,
# or the one built at packages/envoy's pin. PROVEN_SESSIONS_EVIDENCE_DIR (default a fresh directory
# under TMPDIR, or /tmp when it is unset, kept and printed) keeps the script's transcript and,
# under control/ and run/, each run's transcript, the nats-server's log, the daemon's, Dispatch's
# (dispatch.log) and the driver's output. Nothing reaches github.com or a deployed Dispatch. A run
# takes four to ten minutes, most of it building Dispatch and the driver. The run around each
# driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# The driver binary runs from the caller's directory, not the package's, so it is told the checkout
# it builds Dispatch from.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
case "$*" in
  '' | --control) ;;
  *) refuse "unknown arguments '$*': the one argument this script takes is --control, which runs the control alone" ;;
esac
# The library keeps its own `evidence`, which sourcing it resets, so the run's root is another name.
evidence_root=${PROVEN_SESSIONS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-proven-sessions-evidence.XXXXXXXX")}

# control_failed_at_the_forged_writes fails unless the control's run, which ended with status, ended
# 1 with the two forged writes failed on Dispatch taking them, no other check failed, and every
# other check held, as its proof.log says.
control_failed_at_the_forged_writes() {
  local status=$1 log=$evidence_root/control/proof.log name failed
  [ "$status" -eq 1 ] || fail "the control's run ended with status $status, want 1 (its checks failed); see $log"
  for name in proven-sessions-setting daemon-role-holders-carry-the-proof managing-architect-todo-taken named-architect-without-proof-refused; do
    grep -q "^ok $name (" "$log" || fail "$name did not hold in the control's run, so it did not fail at the forged writes alone; see $log"
  done
  for name in forged-role-holders-refused forged-architect-todo-refused; do
    grep -q "^FAIL $name: Dispatch took the forged write: " "$log" ||
      fail "$name did not fail on Dispatch taking the forged write with the project's proven sessions off, so the proof's refusal is not shown to be the setting's; see $log"
  done
  failed=$(grep -c '^FAIL ' "$log") || true
  [ "$failed" -eq 2 ] || fail "the control's run printed $failed FAIL lines, want the two forged writes' alone; see $log"
}

if [ "$*" = --control ]; then
  export LEGION_E2E_PROVEN_SESSIONS=off
  live_daemon_proof 'proven sessions control' proven-sessions-control TestProvenSessionsLive "$evidence_root/control"
else
  proven_sessions_started=$SECONDS
  mkdir -p "$evidence_root"
  transcript_to "$evidence_root/transcript.log"
  # Each run sets its own work directory, broker and EXIT trap in a subshell, so this shell's work
  # stays the shared driver's directory, which only this shell removes.
  finish() {
    local status=$?
    [ -z "$work" ] || rm -rf "$work"
    run_verdict "$status" \
      "proven sessions e2e: PASS in $((SECONDS - proven_sessions_started))s (evidence: $evidence_root)" \
      "proven sessions e2e: FAIL at $check after $((SECONDS - proven_sessions_started))s (evidence: $evidence_root)"
  }
  trap finish EXIT

  begin prerequisites
  require_test_pg_dsn go awk python3
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-proven-sessions-driver.XXXXXXXX")
  require_nats_server
  export LEGION_E2E_NATS_BIN=$nats_bin
  pass

  begin driver
  proven_sessions_driver=$work/proven-sessions.test
  build_daemon_driver "$proven_sessions_driver" || fail "the driver did not build"
  note "built $proven_sessions_driver with -tags e2e; the control and the proof both run it"
  pass

  begin control
  status=0
  export LEGION_E2E_PROVEN_SESSIONS=off
  (
    live_daemon_proof 'proven sessions control' proven-sessions-control TestProvenSessionsLive \
      "$evidence_root/control" '' "$proven_sessions_driver"
  ) || status=$?
  control_failed_at_the_forged_writes "$status"
  note "with proven sessions off, Dispatch took the forged role holders and the forged architect's todo, and every other check held"
  pass

  begin proof
  export LEGION_E2E_PROVEN_SESSIONS=on
  (
    live_daemon_proof 'proven sessions' proven-sessions TestProvenSessionsLive \
      "$evidence_root/run" '' "$proven_sessions_driver"
  )
  pass
  run_end
fi
