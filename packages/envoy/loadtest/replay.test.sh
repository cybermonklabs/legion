#!/usr/bin/env bash
# Test the local replay's stack checks without starting the load-test stack.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(mktemp -d)
trap 'rm -rf -- "$ROOT"' EXIT

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# One failed executable read must not hide the live PID from the same check that replay uses.
# A persistent failure and a successful read of another executable still mean no verified PID.
mkdir -p "$ROOT/run"
printf '%s\n' "$$" >"$ROOT/run/dispatch.pid"
cat >"$ROOT/stack.json" <<'JSON'
{"name":"replay-probe","ports":{"postgres":0,"proxy":0,"proxy_stats":0,"nats":0,"nats_monitor":0,"listener":0,"envoy_proxy":0,"dispatch":0,"pprof":0,"metrics":0}}
JSON
export PROBE_PID=$$
readlink() {
  if [ "$1" != "/proc/$PROBE_PID/exe" ]; then
    command readlink "$@"
    return
  fi
  case $PROBE_MODE in
    once)
      if [ ! -f "$LOADTEST_ROOT/probed" ]; then
        touch "$LOADTEST_ROOT/probed"
        return 1
      fi
      printf '%s (deleted)\n' "$LOADTEST_ROOT/bin/envoy-dispatch"
      ;;
    always) return 1 ;;
    other) printf '%s\n' /other/envoy-dispatch ;;
  esac
}
export -f readlink

out=$(LOADTEST_ROOT="$ROOT" PROBE_MODE=once bash "$here/stack.sh" status)
[[ $out =~ dispatch[[:blank:]]+running\ pid\ $$[[:blank:]] ]] ||
  fail "stack lost live Dispatch after one failed readlink: $out"
for mode in always other; do
  out=$(LOADTEST_ROOT="$ROOT" PROBE_MODE="$mode" bash "$here/stack.sh" status)
  [[ $out =~ dispatch[[:blank:]]+stopped[[:blank:]] ]] ||
    fail "stack accepted a PID without a verified Dispatch executable ($mode): $out"
done
printf 'PASS: Dispatch PID check tolerates one failed executable read and still rejects unreadable and foreign executables\n'
unset -f readlink

# Use the real replay functions with a stand-in Postgres to check when prepare calls the repair.
# shellcheck source=packages/envoy/loadtest/replay.sh
source "$here/replay.sh"
need_stack() { :; }
running() { [ "$1" = postgres ]; }
db_exists() { :; }
binary_of() { command -v bash; }
stop_one() { :; }
note() { :; }
die() { fail "$*"; }
psql_db() {
  [ "$*" = dispatch_replay_seed ] || fail "repair reached the wrong database: $*"
  : >"$ROOT/repair-called"
}
sql() {
  case "$1:$2" in
    'postgres:drop database if exists dispatch_replay_1234567890abcdef') ;;
    'postgres:create database dispatch_replay_1234567890abcdef template dispatch_replay_seed')
      [ -f "$ROOT/repair-called" ] || fail "prepare cloned the seed before calling the repair"
      exit 42 # Stop at the clone; no stack processes are started.
      ;;
    *) fail "unexpected SQL: $1 $2" ;;
  esac
}

BIN=$ROOT/bin
LOGS=$ROOT/logs
rec=$REPLAY_DIR/prepared/1234567890abcdef.json
mkdir -p "$BIN" "$(dirname -- "$rec")"
printf '%s\n' '{"dispatch_binary_sha256":"1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef","dispatch_commit":"test","newest_migration":20261111210103}' >"$BIN/envoy-dispatch.json"
printf '%s\n' '{"seed_dump_sha256":"same-dump","migration":114,"check_passed":true}' >"$REPLAY_DIR/seed-restored.json"
printf '%s\n' '{"seed_dump_sha256":"same-dump"}' >"$rec"
out=$(cmd_reset_replay 2>&1) && fail "reset accepted a prepared template made before the repair"
[[ $out == *"predates the replay seed repair"* ]] || fail "unexpected reset refusal: $out"
rc=0
(cmd_replay_prepare) || rc=$?
((rc == 42)) || fail "prepare did not replace the uncorrected template (exit $rc)"
printf '%s\n' '{"seed_dump_sha256":"same-dump","seed_repaired":true}' >"$rec"
touch_prepared() { printf '%s\n' "$1" >"$ROOT/reused"; }
cmd_replay_prepare
[[ $(<"$ROOT/reused") == "$rec" ]] || fail "prepare did not reuse a template made after the repair"
printf 'PASS: replay calls the seed repair before cloning, refuses an old prepared template at reset, and reuses a repaired template\n'
