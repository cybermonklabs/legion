#!/usr/bin/env bash
# The real-process proof of Dispatch's transaction log: the logger in a real envoy-dispatch,
# on real PostgreSQL connections as a login that is no superuser, and the actual reader,
# `envoy-dispatch long-transactions`, over the process's own stderr log and over the captured
# Cloud Logging export with that log's lines in it. It runs TestTransactionObserverLive of
# packages/envoy/cmd/dispatch/transaction_observer_e2e_test.go (build tag e2e), which drives a
# controlled transaction on every way and every source of connections the transaction inventory
# names through the authenticated test hook POST /api/v1/transactions/_test/fixture, and runs each
# negative control against the logs of those running transactions. Each case and each control is
# one subtest, named after it; scripts/e2e/docs/dispatch-transaction-observer.md maps them.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] [TRANSACTION_OBSERVER_EVIDENCE_DIR=<directory>] \
#     bash scripts/e2e/dispatch-transaction-observer.sh
#
# LEGION_TEST_PG_DSN is required and must name a loopback host (lib/loopback-dsn.sh), as a login
# that may create a login and a database, with pgvector available: the test makes a login of its
# own, an empty database that login owns with the vector and btree_gin extensions, starts the
# process as that login, which migrates the database at boot, and drops both when it ends. The
# server must allow production's pool sizes for each process (CI's, with max_connections=1030):
# the fixtures run side by side, and a scaled pool would make them wait for connections.
# DISPATCH_BIN names the envoy-dispatch that serves and reads; unset, the script builds
# ./cmd/dispatch from this checkout.
# TRANSACTION_OBSERVER_EVIDENCE_DIR, where set, keeps the process's log, its Cloud Logging export,
# every reading of the reader and go test's output; unset, they stay in the work directory.
#
# Needs go and python3 (lib/loopback-dsn.py); it starts no container. The work directory, under
# TMPDIR, holds the binary, the tests' temporary files and, without an evidence directory, the
# evidence: removed when the run passes, kept without the binary and printed when it fails. The
# last line is the verdict, read from the test's own `--- PASS`, `--- FAIL` and `--- SKIP` lines
# and never from go test's exit status alone: PASS names how many subtests passed, FAIL names every
# subtest that failed or was skipped.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
test_name=TestTransactionObserverLive

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# The script's inputs, read before the sweep below drops every DISPATCH_* variable.
dsn=${LEGION_TEST_PG_DSN:-}
dispatch_bin=${DISPATCH_BIN:-}
evidence=${TRANSACTION_OBSERVER_EVIDENCE_DIR:-}

# A Legion pane exports the real listener, the real Dispatch and an nkey for the real NATS; nothing
# this run starts inherits any of it, nor a TRANSACTION_OBSERVER_E2E_* value the script did not set.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them (require_loopback_dsn in lib/loopback-dsn.sh).
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | TRANSACTION_OBSERVER_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
failed=''
skipped=''
passed_count=0

# cleanup prints the run's last line through lib/run-verdict.sh. The work directory goes with a
# pass; a failed run keeps it without the binary.
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin"
    fi
  fi
  run_verdict "$rc" \
    "dispatch transaction observer e2e: PASS in $((SECONDS - started))s: $passed_count subtests passed" \
    "dispatch transaction observer e2e: FAIL at $check after $((SECONDS - started))s${failed:+, failing: $failed}${skipped:+, skipped: $skipped}${work:+ (logs: $work)}${evidence:+ (evidence: $evidence)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$dsn" ] ||
  fail "LEGION_TEST_PG_DSN is required: it names a loopback PostgreSQL server the test makes and drops its login and database on (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in go python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
# require_loopback_dsn assigns db_host the host libpq reads, or its refusal (printf -v).
db_host=''
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" "the test makes and drops a login and a database there" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
fi
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-transaction-observer.XXXXXXXX")
note "work directory $work"
mkdir -p "$work/bin" "$work/tmp"
if [ -z "$evidence" ]; then
  evidence=$work/evidence
fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
note "evidence directory $evidence"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
pass

begin tests
log=$evidence/go-test.log
status=0
# TMPDIR is the work directory's, so every temporary file of the test goes with it. The settings
# are assignments in front of go, which bash puts in go's environment and in no process's
# arguments: the database URL can hold a password (scripts/e2e/docs/lib/source-scan.md).
DISPATCH_TEST_DATABASE_URL="$dsn" \
  TRANSACTION_OBSERVER_E2E_DISPATCH_BIN="$dispatch_bin" \
  TRANSACTION_OBSERVER_E2E_EVIDENCE="$evidence" \
  TMPDIR="$work/tmp" \
  go -C "$root/packages/envoy" test -tags e2e -count=1 -v -timeout 30m -run "^${test_name}\$" ./cmd/dispatch 2>&1 | tee "$log" || status=$?
# The verdict is the test's own lines: a subtest that failed or was skipped is named, and a run
# whose test did not print `--- PASS` fails whatever go test exited with.
failed=$(sed -n 's/^ *--- FAIL: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
skipped=$(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
passed_count=$(grep -c '^  *--- PASS: ' "$log" || true)
[ -z "$failed" ] || fail "the test failed (go test exited $status)"
[ -z "$skipped" ] || fail "subtests were skipped, so their cases were not run"
missing=$(go_tests_passed "$log" "$test_name") || fail "$missing printed no --- PASS line (go test exited $status)"
[ "$status" -eq 0 ] || fail "go test exited $status with no subtest failed"
pass
run_end
