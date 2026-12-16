#!/usr/bin/env bash
# The live proof that Dispatch publishes the Legion daemon's step and plan writes as records: rows of
# the events log that no issue owns, published on notifications.dispatch.record.<PROJECT>.<KEY>.<type>,
# which never move the issue's last_seq, the expected_sequence fence or the unread dot. It runs the
# builds it is given, each made by packages/envoy/scripts/build-dispatch-build.sh (a directory with
# envoy-dispatch, web/, dispatch.js and COMMIT), on a NATS, a fake Envoy and a fake GitHub of its own,
# and acc.ts beside it drives each one over HTTP. scripts/e2e/docs/dispatch-record-events.md says
# what each mode proves and which build is its negative control.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_RECORD_EVENTS_EVIDENCE_DIR=<dir>] \
#     bash scripts/e2e/dispatch-record-events/run.sh <mode> <label> <build> [<build>]
#
# Modes and their builds:
#   core      <build>              one record per write that sets a field, on the record family alone,
#                                  in no issue's event list, and the issue's sequence unmoved; with
#                                  EVENT_STORE_BIN and EVENT_STORE_SCHEMA_DIR, the event store's read of it
#                                  too (store.sh beside this script)
#   txn       <build>              a refused record insert fails its write and keeps nothing
#   scope     <build>              a real cmd/listener gives a session the records of its projects
#                                  alone (scope.ts beside this script holds the sessions);
#                                  DISPATCH_RECORD_EVENTS_LISTENER may name a directory holding a
#                                  listener and fixturebuckets to use instead of the build's own
#   roll      <build> <previous>   the release before holds the outbox while <build> serves beside it
#   rollback  <build> <previous>   the release before serves again, alone and beside <build>
#   browser   <server> <web>       the unread dot in Chromium, <web>'s web build served by <server>
#
# DATABASE_URL is a postgres:// or postgresql:// URL of a loopback PostgreSQL (lib/loopback-dsn.sh)
# whose role may create databases: each run creates one of its own there and drops it when the run
# passes. acc.ts gets that URL and the run's database name in its environment (ACC_DATABASE_URL,
# ACC_DATABASE_NAME), and it and this script give psql the password in PGPASSWORD alone, so no
# process's arguments hold it. The checkout needs `bun install --frozen-lockfile` at its root.
# DISPATCH_RECORD_EVENTS_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# receives the logs, the state acc.ts passes between its phases, and bus.jsonl, every message the
# run's NATS carried under notifications.dispatch.>. No credential is printed: the agent token and
# the App key are minted for the run.
set -euo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
here=$root/scripts/e2e/dispatch-record-events
started=$SECONDS
check=setup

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
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=../lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=../lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

mode=${1:-}
label=${2:-}
[ $# -lt 2 ] || shift 2
builds=("$@")
database_url=${DATABASE_URL:-}
evidence=${DISPATCH_RECORD_EVENTS_EVIDENCE_DIR:-}
listener_bin=${DISPATCH_RECORD_EVENTS_LISTENER:-}
browser_expect=${DISPATCH_RECORD_EVENTS_BROWSER_EXPECT:-records-dark}
# The INFRA-979 event store's consumer and the checkout its schema comes from: with both,
# the core mode runs the store beside the server and reads what it stored (store.sh).
store_bin=${EVENT_STORE_BIN:-}
store_infra=${EVENT_STORE_SCHEMA_DIR:-}
store_started=''

# A Legion pane exports the real listener, the real Dispatch and an nkey for the real NATS; nothing
# this run starts inherits any of it (results-many-heads.sh says why the PG names go too).
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
run_db=''
db_created=''
nats_pid=''
recorder_pid=''
fake_envoy_pid=''
fake_github_pid=''
keep_a_pid=''
keep_b_pid=''
declare -A dispatch_pids=()

# stop_server NAME stops the server started as NAME.
stop_server() {
  stop_pid "${dispatch_pids[$1]:-}"
  dispatch_pids[$1]=''
}

cleanup() {
  local rc=$1 name
  trap - EXIT INT TERM
  set +e
  for name in "${!dispatch_pids[@]}"; do stop_server "$name"; done
  stop_pid "${scope_pid:-}"
  stop_pid "$recorder_pid"
  stop_pid "$fake_github_pid"
  stop_pid "$fake_envoy_pid"
  stop_pid "$nats_pid"
  stop_pid "$keep_a_pid"
  stop_pid "$keep_b_pid"
  [ -z "$store_started" ] || EVENT_STORE_BIN=$store_bin EVENT_STORE_SCHEMA_DIR=$store_infra bash "$here/store.sh" stop "$evidence/store"
  if run_passed "$rc"; then
    [ -z "$db_created" ] || psql_env DATABASE_URL -X -q -v ON_ERROR_STOP=1 -c "drop database if exists $run_db with (force)" >/dev/null
    [ -z "$work" ] || rm -rf "$work"
  elif [ -n "$db_created" ]; then
    echo "the run's database kept on the DATABASE_URL server: $run_db" >&2
  fi
  run_verdict "$rc" \
    "dispatch record events $mode $label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "dispatch record events $mode $label: FAIL at $check after $((SECONDS - started))s${evidence:+ (evidence: $evidence)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
case "$mode" in
  core | txn | scope) want=1 ;;
  roll | rollback | browser) want=2 ;;
  *) fail "mode must be core, txn, scope, roll, rollback or browser, not '$mode'" ;;
esac
[[ "$label" =~ ^[a-z0-9][a-z0-9-]*$ ]] || fail "label '$label' must be lowercase letters, digits and hyphens"
[ "${#builds[@]}" -eq "$want" ] || fail "mode $mode takes $want build directories, not ${#builds[@]}"
for build in "${builds[@]}"; do
  for part in envoy-dispatch web COMMIT; do
    [ -e "$build/$part" ] || fail "$build has no $part: give a directory build-dispatch-build.sh wrote"
  done
done
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL server this run creates a database on"
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL: the run takes its password out for psql's environment" ;;
esac
for tool in go bun curl psql openssl python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run creates and drops a database there" || fail "$db_host"
run_db=dispatch_record_events_$(openssl rand -hex 4)
run_database_url run_url DATABASE_URL "$database_url" "$run_db" "this run creates and drops a database there" || fail "$run_url"
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-record-events.XXXXXXXX")
[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-record-events-evidence.XXXXXXXX")
mkdir -p "$evidence/logs"
note "mode $mode, label $label, builds: $(for build in "${builds[@]}"; do printf '%s ' "$(cat "$build/COMMIT")"; done)"
note "database host $db_host (URL not printed); the run's database is $run_db; evidence $evidence"
pass

begin stack
psql_env DATABASE_URL -X -q -v ON_ERROR_STOP=1 -c "create database $run_db" >/dev/null || fail "could not create $run_db"
db_created=1
go -C "$root/packages/envoy" build -o "$work/natsd" ./internal/testnats/cmd/natsd || fail "./internal/testnats/cmd/natsd did not build"
start_process nats "$work/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$evidence/logs/nats.log"
nats_url=nats://$(report_address "$evidence/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address"
# The fakes take a port number (FAKE_ENVOY_PORT, FAKE_GITHUB_PORT) rather than a held socket: the
# kernel picks a free one, which is free again when the fake binds it unless another process took it
# in between, and await_start then names the fake's log.
free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'; }
envoy_port=$(free_port)
github_port=$(free_port)
FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy to answer /healthz" curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
FAKE_GITHUB_PORT=$github_port start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
agent_token=$(openssl rand -hex 24)
# Two servers on one database refuse each other unless both sign cookies with one key
# (processes.Register); under the dev sign-in that key derives from DISPATCH_DEV_SIGNIN_SHARED_KEY,
# which every server of the run gets.
signing_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
: >"$evidence/bus.jsonl"
start_process recorder bun "$here/acc.ts" record --nats "$nats_url" --bus "$evidence/bus.jsonl"
keep_port keep_a port_a
keep_port keep_b port_b
pass

# start_server NAME BUILD KEEPER PORT [WEB] starts BUILD's envoy-dispatch as NAME on the port KEEPER
# holds, on the run's database, serving WEB's web build (BUILD's own by default), with the settings
# verification-results.sh gives a server and nothing else.
start_server() {
  local name=$1 build=$2 keeper=$3 port=$4 web=${5:-$2} pid_var
  start_kept "server_$name" "$keeper" DISPATCH_LISTEN_FD \
    --setting PATH="$PATH" --setting TMPDIR="$work" --setting HOME=/nonexistent \
    --setting XDG_CACHE_HOME=/nonexistent --setting XDG_CONFIG_HOME=/nonexistent --setting XDG_DATA_HOME=/nonexistent \
    --setting DATABASE_URL="$run_url" --setting DISPATCH_AGENT_TOKEN="$agent_token" \
    --setting DISPATCH_APP_CLIENT_ID=Iv1.e2efake --setting DISPATCH_APP_PEM_B64="$app_pem" \
    --setting DISPATCH_DEV_SIGNIN=1 --setting DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$github_port" \
    --setting DISPATCH_IDENTITY=cookie --setting DISPATCH_INSECURE_COOKIE=1 \
    --setting DISPATCH_SERVER_URL="http://127.0.0.1:$port" --setting DISPATCH_TEST_HOOKS=1 \
    --setting DISPATCH_DEV_SIGNIN_SHARED_KEY="$signing_key" \
    --setting DISPATCH_WEB_DIST="$web/web" \
    --setting ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token" \
    --setting ENVOY_URL="http://127.0.0.1:$envoy_port" --setting NATS_URLS="$nats_url" \
    -- "$build/envoy-dispatch"
  pid_var=server_${name}_pid
  dispatch_pids[$name]=${!pid_var}
  await_start "server_$name" "${dispatch_pids[$name]}" 180 "$name ($(cat "$build/COMMIT")) to answer /healthz" \
    curl -fsS --max-time 2 "http://127.0.0.1:$port/healthz"
  note "$name serves $(cat "$build/COMMIT") on 127.0.0.1:$port"
}

# drive PHASE URL [ARG...] runs one phase of acc.ts against the server at URL.
drive() {
  local phase=$1 url=$2
  shift 2
  ACC_AGENT_TOKEN=$agent_token ACC_DATABASE_URL=$database_url ACC_DATABASE_NAME=$run_db \
    bun "$here/acc.ts" "$phase" --dispatch "$url" --nats "$nats_url" --bus "$evidence/bus.jsonl" \
    --state "$evidence/state.json" "$@" 2>&1 | tee -a "$evidence/driver.log"
  return "${PIPESTATUS[0]}"
}

# repeated_errors NAME passes when no ERROR line of NAME's log repeats its message three times or more.
repeated_errors() {
  local log=$evidence/logs/server_$1.log repeats
  repeats=$(grep -o 'level=ERROR msg="[^"]*"' "$log" 2>/dev/null | sort | uniq -c | awk '$1 >= 3') || true
  [ -z "$repeats" ] || {
    note "repeated ERROR lines in $1's log:"
    note "$repeats"
    return 1
  }
}

# signal_server SIGNAL NAME sends SIGNAL to the server NAME, only while its pid is still that process.
signal_server() {
  local pid=${dispatch_pids[$2]:-}
  [ -n "$pid" ] && [ "$(proc_start "$pid")" = "${started_at[$pid]:-}" ] || fail "server $2 is not the process the run started"
  kill -s "$1" "$pid"
}

# stamp NAME writes the time now into the run's state as NAME.
stamp() {
  python3 - "$evidence/state.json" "$1" <<'PY'
import datetime, json, os, sys
path, name = sys.argv[1], sys.argv[2]
state = json.load(open(path)) if os.path.exists(path) else {}
state[name] = datetime.datetime.now(datetime.timezone.utc).isoformat()
json.dump(state, open(path, "w"), indent=2)
PY
}

new=${builds[0]}
case "$mode" in
  core | txn)
    begin "$mode"
    start_server new "$new" keep_a "$port_a"
    if [ "$mode" = core ] && [ -n "$store_bin" ] && [ -n "$store_infra" ]; then
      store_started=1
      EVENT_STORE_BIN=$store_bin EVENT_STORE_SCHEMA_DIR=$store_infra bash "$here/store.sh" start "$nats_url" "$evidence/store" ||
        fail "store.sh could not start the event store"
    fi
    drive "$mode" "http://127.0.0.1:$port_a" || fail "acc.ts $mode failed"
    if [ -n "$store_started" ]; then
      EVENT_STORE_BIN=$store_bin EVENT_STORE_SCHEMA_DIR=$store_infra bash "$here/store.sh" read "$evidence/store" 2>&1 | tee -a "$evidence/driver.log"
      [ "${PIPESTATUS[0]}" = 0 ] || fail "the event store's read of the run failed or could not tell (store.sh read)"
    fi
    pass
    ;;
  scope)
    begin scope
    start_server new "$new" keep_a "$port_a"
    # The listener and fixturebuckets of the build's own commit (build-listener.sh), unless
    # DISPATCH_RECORD_EVENTS_LISTENER names a directory that holds both, such as a mutant's.
    listener_dir=${listener_bin:-$work/listener}
    if [ -z "$listener_bin" ]; then
      bash "$here/build-listener.sh" "$new" "$listener_dir" || fail "build-listener.sh could not build the listener of $new"
    fi
    [ -x "$listener_dir/listener" ] && [ -x "$listener_dir/fixturebuckets" ] ||
      fail "$listener_dir holds no listener and fixturebuckets"
    # s1 holds PA alone and s2 both; each asks for the record family's wildcard and each project's
    # topic, and keeps what the edge admits (scope.ts). The writes start once both sessions hold
    # their topics, and scope.ts runs on for its seconds to take every frame.
    start_process scope bun "$here/scope.ts" --nats "$nats_url" --listener "$listener_dir/listener" \
      --fixturebuckets "$listener_dir/fixturebuckets" --project PA --control-project PA,PB \
      --topic 'notifications.dispatch.record.>' --topic 'notifications.dispatch.record.PA.>' \
      --topic 'notifications.dispatch.record.PB.>' --out "$evidence/scope.jsonl" --seconds 45 \
      --ready "$work/scope.ready"
    await_start scope "$scope_pid" 60 "scope.ts's sessions to hold their topics" test -e "$work/scope.ready"
    drive scope-write "http://127.0.0.1:$port_a" --project PA,PB || fail "acc.ts scope-write failed"
    scope_status=0
    wait "$scope_pid" || scope_status=$?
    [ "$scope_status" = 0 ] || fail "scope.ts exited $scope_status (3 is a probe that never came: the count is unknown); see $evidence/logs/scope.log"
    drive scope-judge "http://127.0.0.1:$port_a" --scope-out "$evidence/scope.jsonl" || fail "acc.ts scope-judge failed"
    pass
    ;;
  roll)
    previous=${builds[1]}
    begin "roll: the release before serves alone and holds the outbox"
    start_server previous "$previous" keep_a "$port_a"
    drive roll-seed "http://127.0.0.1:$port_a" || fail "acc.ts roll-seed failed"
    pass
    begin "roll: this build serves beside the release before"
    start_server new "$new" keep_b "$port_b"
    drive roll-old "http://127.0.0.1:$port_b" || fail "acc.ts roll-old failed"
    repeated_errors previous || fail "the release before repeats an ERROR line while this build writes records"
    repeated_errors new || fail "this build repeats an ERROR line while the release before holds the outbox"
    pass
    begin "roll: the release before stops"
    stamp prev_stopped_at
    stop_server previous
    drive roll-new "http://127.0.0.1:$port_b" || fail "acc.ts roll-new failed"
    pass
    ;;
  rollback)
    previous=${builds[1]}
    begin "rollback: this build migrates and serves alone"
    start_server new "$new" keep_b "$port_b"
    drive rb-seed "http://127.0.0.1:$port_b" || fail "acc.ts rb-seed failed"
    stop_server new
    pass
    begin "rollback: the release before serves alone on the migrated database"
    start_server previous "$previous" keep_a "$port_a"
    drive rb-old "http://127.0.0.1:$port_a" || fail "acc.ts rb-old failed"
    stop_server previous
    pass
    begin "rollback: both serve, and the release before takes the outbox"
    start_server new "$new" keep_b "$port_b"
    drive await-holder "http://127.0.0.1:$port_b" || fail "this build took no outbox hold"
    new_holder=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["holder"])' "$evidence/state.json")
    start_server previous "$previous" keep_a "$port_a"
    # The outbox hold lasts 6 s past its last renewal (outbox/lease.go). This build, stopped, renews
    # nothing, so the release before takes the hold; once it runs again this build finds the hold
    # another's, stands by, and serves writes.
    signal_server STOP new
    if ! drive await-holder "http://127.0.0.1:$port_a" --not "$new_holder"; then
      signal_server CONT new
      fail "the release before did not take the outbox"
    fi
    signal_server CONT new
    await_start server_new "${dispatch_pids[new]}" 60 "this build to answer again" curl -fsS --max-time 2 "http://127.0.0.1:$port_b/healthz"
    drive rb-both "http://127.0.0.1:$port_b" || fail "acc.ts rb-both failed"
    stop_server new
    drive rb-window "http://127.0.0.1:$port_a" || fail "acc.ts rb-window failed"
    pass
    ;;
  browser)
    web=${builds[1]}
    begin "browser: $(cat "$new/COMMIT")'s server with $(cat "$web/COMMIT")'s web build, expecting $browser_expect"
    start_server new "$new" keep_a "$port_a" "$web"
    drive browser-seed "http://127.0.0.1:$port_a" || fail "acc.ts browser-seed failed"
    ACC_AGENT_TOKEN=$agent_token ACC_DATABASE_URL=$database_url ACC_DATABASE_NAME=$run_db \
      bun "$here/browser.ts" --dispatch "http://127.0.0.1:$port_a" --nats "$nats_url" --bus "$evidence/bus.jsonl" \
      --state "$evidence/state.json" --expect "$browser_expect" --evidence "$evidence" 2>&1 | tee -a "$evidence/driver.log"
    [ "${PIPESTATUS[0]}" = 0 ] || fail "browser.ts failed"
    pass
    ;;
esac
run_end
