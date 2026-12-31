#!/usr/bin/env bash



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

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | FAKE_* | AGENT_SECRETS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done
# shellcheck source-path=SCRIPTDIR source=../lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"

work=''
run_db=''
db_created=''
nats_pid=''
recorder_pid=''
fake_envoy_pid=''
fake_github_pid=''
keep_a_pid=''
declare -A dispatch_pids=()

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
  stop_pid "$dispatch_broker_pid"
  stop_pid "$keep_a_pid"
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
  browser) want=2 ;;
  *) fail "mode must be core, txn, scope or browser, not '$mode'" ;;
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
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/natsd" ./internal/testnats/cmd/natsd || fail "./internal/testnats/cmd/natsd did not build"
start_process nats "$work/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store"
await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
  grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$evidence/logs/nats.log"
nats_url=nats://$(report_address "$evidence/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address"
free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'; }
envoy_port=$(free_port)
github_port=$(free_port)
FAKE_ENVOY_PORT=$envoy_port start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy to answer /healthz" curl -fsS --max-time 2 "http://127.0.0.1:$envoy_port/healthz"
FAKE_GITHUB_PORT=$github_port start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to answer /healthz" curl -fsS --max-time 2 "http://127.0.0.1:$github_port/healthz"
bun_bin=$(pinned_bun "the run starts this checkout's fake secrets broker, packages/dispatch/e2e/fake-broker.ts, on it") || exit 1
dispatch_broker_start
agent_token=$(openssl rand -hex 24)
app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the throwaway App key"
: >"$evidence/bus.jsonl"
start_process recorder bun "$here/acc.ts" record --nats "$nats_url" --bus "$evidence/bus.jsonl"
keep_port keep_a port_a
pass

start_server() {
  local name=$1 build=$2 keeper=$3 port=$4 web=${5:-$2}
  setting_flags "${dispatch_broker_dispatch_env[@]}"
  start_kept "server_$name" "$keeper" DISPATCH_LISTEN_FD "${setting_flags[@]}" \
    --setting PATH="$PATH" --setting TMPDIR="$work" --setting HOME=/nonexistent \
    --setting XDG_CACHE_HOME=/nonexistent --setting XDG_CONFIG_HOME=/nonexistent --setting XDG_DATA_HOME=/nonexistent \
    --setting DATABASE_URL="$run_url" --setting DISPATCH_AGENT_TOKEN="$agent_token" \
    --setting DISPATCH_APP_CLIENT_ID=Iv1.e2efake --setting DISPATCH_APP_PEM_B64="$app_pem" \
    --setting DISPATCH_DEV_SIGNIN=1 --setting DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$github_port" \
    --setting DISPATCH_IDENTITY=cookie --setting DISPATCH_INSECURE_COOKIE=1 \
    --setting DISPATCH_SERVER_URL="http://127.0.0.1:$port" --setting DISPATCH_TEST_HOOKS=1 \
    --setting DISPATCH_WEB_DIST="$web/web" \
    --setting ENVOY_ACCOUNT_TOKEN_FILE="$root/packages/dispatch/e2e/fake-listener-account-token" \
    --setting ENVOY_URL="http://127.0.0.1:$envoy_port" --setting NATS_URLS="$nats_url" \
    --setting ENVOY_MACHINE_ID=dispatch-local \
    -- "$build/envoy-dispatch"
  dispatch_pids[$name]=$!
  await_start "server_$name" "${dispatch_pids[$name]}" 180 "$name ($(cat "$build/COMMIT")) to answer /healthz" \
    curl -fsS --max-time 2 "http://127.0.0.1:$port/healthz"
  note "$name serves $(cat "$build/COMMIT") on 127.0.0.1:$port"
}

drive() {
  local phase=$1 url=$2
  shift 2
  ACC_DATABASE_URL=$database_url ACC_DATABASE_NAME=$run_db env "${dispatch_broker_daemon_env[@]}" \
    bun "$here/acc.ts" "$phase" --dispatch "$url" --nats "$nats_url" --bus "$evidence/bus.jsonl" \
    --state "$evidence/state.json" "$@" 2>&1 | tee -a "$evidence/driver.log"
  return "${PIPESTATUS[0]}"
}

new=${builds[0]}
case "$mode" in
  core | txn)
    begin "$mode"
    start_server new "$new" keep_a "$port_a"
    drive "$mode" "http://127.0.0.1:$port_a" || fail "acc.ts $mode failed"
    pass
    ;;
  scope)
    begin scope
    start_server new "$new" keep_a "$port_a"
    listener_dir=${listener_bin:-$work/listener}
    if [ -z "$listener_bin" ]; then
      bash "$here/build-listener.sh" "$new" "$listener_dir" || fail "build-listener.sh could not build the listener of $new"
    fi
    [ -x "$listener_dir/listener" ] && [ -x "$listener_dir/fixturebuckets" ] ||
      fail "$listener_dir holds no listener and fixturebuckets"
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
  browser)
    web=${builds[1]}
    begin "browser: $(cat "$new/COMMIT")'s server with $(cat "$web/COMMIT")'s web build, expecting $browser_expect"
    start_server new "$new" keep_a "$port_a" "$web"
    drive browser-seed "http://127.0.0.1:$port_a" || fail "acc.ts browser-seed failed"
    ACC_DATABASE_URL=$database_url ACC_DATABASE_NAME=$run_db env "${dispatch_broker_daemon_env[@]}" \
      bun "$here/browser.ts" --dispatch "http://127.0.0.1:$port_a" --nats "$nats_url" --bus "$evidence/bus.jsonl" \
      --state "$evidence/state.json" --expect "$browser_expect" --evidence "$evidence" 2>&1 | tee -a "$evidence/driver.log"
    [ "${PIPESTATUS[0]}" = 0 ] || fail "browser.ts failed"
    pass
    ;;
esac
run_end
