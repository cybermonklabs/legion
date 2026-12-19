#!/usr/bin/env bash
# The live proof that this checkout's daemon leaves an outbox row it cannot read in place, and
# that an earlier build reads the database this checkout migrated. A row a newer build wrote, of a
# kind, a crit name or an enumerated value this build does not know, stays unclaimed, unretried
# and unchanged, holds only its own lane, and is logged once and counted by kind, while every other
# lane runs, and a row that carries only a key no crit names runs as any row does. The build before
# this change retries each such row with no end.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/outbox-unreadable-two-builds.sh --base-commit <rev>
#
# --base-commit is required and names the earlier build, such as the merge base of this change and
# main. Its tree is taken with `git archive` into the run's own work directory, so the checkout is
# never touched, and this checkout's driver, packages/daemon/internal/daemon/
# outbox_unreadable_live_test.go, is laid over it under that tree's own import prefix
# (lib/outbox-unreadable-two-builds.sh's lay_over_base). The driver names no symbol of record or
# store and none the base lacks, so it builds over the base as it builds here. The run builds the
# daemon package's `-tags e2e` test binary once from each tree, in the directory that holds
# internal/record/outbox.go (daemon_dir), and hands each case the one it runs.
#
# LEGION_TEST_PG_DSN is required and must name a loopback host: lib/loopback-dsn.sh's
# require_loopback_env refuses any other host with exit 2 before the run takes or builds anything.
# Its role must be allowed to create databases: the run creates one database of its own there
# (`create database ... strategy file_copy`, with jit off, as the store's Go tests make theirs) and
# every case runs on it, so each case reads what the cases before it left. A run that passes drops
# it; a failed run keeps it and names it. The broker is the run's own: each case starts the
# nats-server LEGION_E2E_NATS_BIN names, or the one the run builds once at packages/envoy's pin.
# Each case also needs what the whole daemon's boot needs: go, git and jj 0.38 or later. The run
# needs tar, awk, psql and python3 with libpq besides. OUTBOX_UNREADABLE_EVIDENCE_DIR (default a
# fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the run's
# transcript and a directory for each case with lib/live-daemon-proof.sh's evidence: the case's
# transcript, the nats-server's log, the daemon's own (daemon.log) and the driver's output
# (proof.log).
#
# The four cases, in order, each lib/live-daemon-proof.sh's run around one test of the driver in
# a subshell of its own:
#
#   head-migrates          this checkout's driver migrates the run's database with this checkout's
#                          migrations, outbox.lane among them, and writes no row
#                          (TestOutboxUnreadableHeadMigrates). It must pass.
#   base-on-head-schema    the base's driver writes a notice and a lifecycle row with no stored
#                          lane, and the base's daemon boots on the database this checkout
#                          migrated, answers /readyz and GET /legion/v1/state 200, and runs each row
#                          within 75 s (TestOutboxUnreadableBaseOnHeadSchema). It must pass.
#   this-build             this checkout's driver writes the rows this checkout cannot read beside
#                          rows it reads, and this checkout's daemon boots on them
#                          (TestOutboxUnreadableRows): it serves, leaves every unreadable row and
#                          the row behind it unrun with no attempt and no lease, runs the other
#                          lanes, finishes the notice that carries a key no crit names, logs one
#                          line for each unreadable row and counts them by kind. It must pass.
#   base-retries           the base's driver over the same rows, with that notice written again
#                          (TestOutboxUnreadableRows). It must fail, its step crit-row-unread must
#                          fail at row-4-attempts with 3 attempts or more, and its step
#                          unknown-field-runs at row-7-runs with 3 attempts or more: the base
#                          decodes strictly and retries with no end the notice whose crit names a
#                          key it does not know and the notice that carries a key it does not
#                          know. Its other steps are printed as they came.
#
# The run's last line is `outbox unreadable two builds e2e: PASS|FAIL ...`, printed through
# lib/run-verdict.sh. Exit 2 is an input the run refuses; exit 1 is every other failure.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
driver_path=internal/daemon/outbox_unreadable_live_test.go

base_commit=''
base_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --base-commit takes the commit of the earlier build" >&2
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

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/outbox-unreadable-two-builds.sh
. "$root/scripts/e2e/lib/outbox-unreadable-two-builds.sh"

# The run's own state, global because its EXIT trap reads it; work and evidence are each case's,
# in lib/live-daemon-proof.sh. database_url is the run's database as run_database_url_env gives it.
run_work=''
run_evidence=''
database=''
database_url=''
database_created=''
case_status=0
started=$SECONDS

# run_cleanup drops the run's database where the run passed and names it where it did not,
# removes the work directory, and prints the run's last line through lib/run-verdict.sh, then waits
# for the transcript's tee to write it, as lib/live-daemon-proof.sh's cleanup does.
run_cleanup() {
  local status=$? verdict_status=0
  trap - EXIT
  set +e
  if [ -n "$database_created" ]; then
    if run_passed "$status"; then
      psql_env LEGION_TEST_PG_DSN -X -q -c "drop database if exists \"$database\" with (force)" >/dev/null 2>&1 ||
        echo "could not drop the run's database $database" >&2
    else
      echo "the run's database is kept: $database" >&2
    fi
  fi
  [ -z "$run_work" ] || rm -rf "$run_work"
  { (run_verdict "$status" \
    "outbox unreadable two builds e2e: PASS in $((SECONDS - started))s (evidence: $run_evidence)" \
    "outbox unreadable two builds e2e: FAIL at $check after $((SECONDS - started))s (evidence: $run_evidence)") 2>&3 ||
    verdict_status=$?; } 3>&2 2>/dev/null
  [ -z "$run_evidence" ] || transcript_close
  exit "$verdict_status"
}
trap run_cleanup EXIT

# build_driver TREE OUT builds the daemon package's `-tags e2e` test binary from the daemon
# directory of TREE into OUT.
build_driver() {
  local dir
  dir=$(daemon_dir "$1") || return 1
  go -C "$dir" test -c -tags e2e -o "$2" ./internal/daemon
}

# run_case NAME TEST DRIVER makes one case: lib/live-daemon-proof.sh's run of the test TEST in the
# driver DRIVER, with its evidence in the run's directory NAME, in a subshell of its own, since
# live_daemon_proof ends the shell it runs in. It sets case_status to the subshell's status, and
# makes a refusal of the caller's input inside the case this run's refusal.
run_case() {
  set +e
  (
    set -e
    live_daemon_proof "outbox unreadable $1" "outbox-unreadable-$1" "$2" "$run_evidence/$1" '' "$3"
  )
  case_status=$?
  set -e
  if [ "$case_status" -eq 2 ]; then
    check=$1
    exit 2
  fi
}

# export_database_url hands every case the run's database, with the shell's xtrace off, so a run
# under `bash -x` traces no password (lib/loopback-dsn.sh says why).
export_database_url() {
  local -
  set +x
  export LEGION_E2E_OUTBOX_UNREADABLE_DSN=$database_url
}

begin prerequisites
if [ "$base_given" != true ] || [ -z "$base_commit" ]; then
  refuse "--base-commit is required: it names the commit of the earlier build, such as the merge base of this change and main"
fi
require_test_pg_dsn go git tar awk psql python3
check_jj
base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
  refuse "--base-commit '$base_commit' names no commit of this repository"
head_sha=$(git -C "$root" rev-parse HEAD)
run_evidence=${OUTBOX_UNREADABLE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-outbox-unreadable-evidence.XXXXXXXX")}
mkdir -p "$run_evidence"
transcript_to "$run_evidence/transcript.log"
run_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-outbox-unreadable.XXXXXXXX")
note "earlier build $base_sha; this checkout $head_sha; evidence $run_evidence"
if [ -z "${LEGION_E2E_NATS_BIN:-}" ]; then
  build_nats_server "$nats_envoy" "$nats_version" "$run_work/bin/nats-server" ||
    fail "could not build nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
  export LEGION_E2E_NATS_BIN=$run_work/bin/nats-server
fi
note "nats-server $("$LEGION_E2E_NATS_BIN" --version) for every case"
pass

begin database
database=outbox_unreadable_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "this run creates and drops a database there" ||
  refuse "$database_url"
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\" strategy file_copy" >/dev/null ||
  fail "could not create the database $database in LEGION_TEST_PG_DSN"
database_created=1
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "alter database \"$database\" set jit = off" >/dev/null ||
  fail "could not set jit off on the database $database"
export_database_url
note "database $database, every case's"
pass

begin trees
mkdir "$run_work/base"
git -C "$root" archive "$base_sha" | tar -x -C "$run_work/base" || fail "could not take the tree of $base_sha"
lay_over_base "$root" "$run_work/base" "$driver_path" || fail "could not lay $driver_path over the tree of $base_sha"
note "the tree of $base_sha in $run_work/base, with this checkout's $driver_path laid over it"
pass

begin drivers
build_driver "$root" "$run_work/head.test" || fail "this checkout's driver did not build"
build_driver "$run_work/base" "$run_work/base.test" || fail "the driver did not build over the tree of $base_sha"
note "built head.test and base.test with -tags e2e"
pass

begin head-migrates
run_case head-migrates TestOutboxUnreadableHeadMigrates "$run_work/head.test"
[ "$case_status" -eq 0 ] || fail "this checkout's driver did not migrate the run's database; see $run_evidence/head-migrates"
pass

begin base-on-head-schema
run_case base-on-head-schema TestOutboxUnreadableBaseOnHeadSchema "$run_work/base.test"
[ "$case_status" -eq 0 ] ||
  fail "the build of $base_sha did not boot and run its rows on the database this checkout migrated; see $run_evidence/base-on-head-schema"
pass

begin this-build
run_case this-build TestOutboxUnreadableRows "$run_work/head.test"
[ "$case_status" -eq 0 ] || fail "this checkout's daemon did not leave the rows it cannot read in place; see $run_evidence/this-build"
pass

begin base-retries
run_case base-retries TestOutboxUnreadableRows "$run_work/base.test"
proof=$run_evidence/base-retries/proof.log
[ "$case_status" -ne 0 ] || fail "the build of $base_sha passed every step, so this proof tells it from this checkout in nothing"
grep -q '^== crit-row-unread$' "$proof" 2>/dev/null ||
  fail "the build of $base_sha reached no step crit-row-unread: it failed before its proof; see $run_evidence/base-retries/transcript.log"
line=$(grep -m1 -E '^FAIL crit-row-unread at ' "$proof") ||
  fail "crit-row-unread passed over $base_sha; it was to fail at row-4-attempts"
case "$line" in
  "FAIL crit-row-unread at row-4-attempts ("*) ;;
  *) fail "crit-row-unread failed over $base_sha elsewhere than at row-4-attempts: $line" ;;
esac
attempts=$(grep -m1 -oE 'row-4-attempts: row [0-9]+ has [0-9]+ attempts' "$proof" | awk '{print $(NF-1)}') ||
  fail "the failure at row-4-attempts names no count of attempts; see $proof"
[ "$attempts" -ge 3 ] || fail "row 4 has $attempts attempts over $base_sha, want 3 or more: the base did not retry it with no end"
note "$line: row 4 has $attempts attempts"
line=$(grep -m1 -E '^FAIL unknown-field-runs at ' "$proof") ||
  fail "unknown-field-runs passed over $base_sha; it was to fail at row-7-runs"
case "$line" in
  "FAIL unknown-field-runs at row-7-runs ("*) ;;
  *) fail "unknown-field-runs failed over $base_sha elsewhere than at row-7-runs: $line" ;;
esac
attempts=$(grep -m1 -oE 'row-7-runs: row [0-9]+ stands with [0-9]+ attempts' "$proof" | awk '{print $(NF-1)}') ||
  fail "the failure at row-7-runs names no count of attempts; see $proof"
[ "$attempts" -ge 3 ] || fail "row 7 has $attempts attempts over $base_sha, want 3 or more: the base did not retry it with no end"
note "$line: row 7 has $attempts attempts"
as_it_came=$(grep -E '^(ok|FAIL) ' "$proof" | grep -v -E '^(ok|FAIL) (crit-row-unread|unknown-field-runs) ' || true)
while IFS= read -r came; do
  [ -z "$came" ] || note "as it came: $came"
done <<<"$as_it_came"
pass
run_end
