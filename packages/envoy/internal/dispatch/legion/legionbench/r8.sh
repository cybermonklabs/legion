#!/usr/bin/env bash
set -euo pipefail

: "${R8_WORK:?R8_WORK must name a scratch directory for the run}"
: "${R8_MAIN:?R8_MAIN must name main's commit}"
: "${R8_HEAD:?R8_HEAD must name this head's commit}"
here=$(cd "$(dirname "$0")" && pwd)
source_dir=${R8_SOURCE:-$(cd "$here/../../../../../.." && pwd)}
work=$R8_WORK
port=${R8_PGPORT:-55432}
now=${R8_NOW:-$(date -u +%Y-%m-%dT00:00:00Z)}
head_facts=${R8_HEAD_FACTS:-1}
profile=${R8_PROFILE:-0}
R8_MAIN=$(git -C "$source_dir" rev-parse "$R8_MAIN^{commit}")
R8_HEAD=$(git -C "$source_dir" rev-parse "$R8_HEAD^{commit}")
server_port=58111
standin_port=13370
pprof_port=58112
nats_port=58113
nats_monitor_port=58114
token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
if [ -z "${PGBIN:-}" ]; then
  PGBIN=$(ls -d /usr/lib/postgresql/*/bin | sort -V | tail -n 1)
fi
mkdir -p "$work/bin" "$work/pglog" "$work/sock" "$work/out" "$work/web"
printf '%s\n' "$token" >"$work/token"
mark() { echo "MARK $(date -u +%FT%TZ) $*"; }

duration_seconds() {
  local rest=$1 total=0
  [[ $rest =~ ^([0-9]+[hms])+$ ]] || return 1
  while [[ $rest =~ ^([0-9]+)([hms])(.*)$ ]]; do
    case ${BASH_REMATCH[2]} in
      h) total=$((total + 10#${BASH_REMATCH[1]} * 3600)) ;;
      m) total=$((total + 10#${BASH_REMATCH[1]} * 60)) ;;
      s) total=$((total + 10#${BASH_REMATCH[1]})) ;;
    esac
    rest=${BASH_REMATCH[3]}
  done
  [ "$total" -gt 0 ] || return 1
  echo "$total"
}

pprof_env=()
profile_seconds=0
case "$profile" in
  0) ;;
  1)
    profile_seconds=$(duration_seconds "${R8_DURATION:-10m}") || {
      echo "FAIL r8 R8_PROFILE=1 profiles for R8_DURATION, which must be whole hours, minutes and seconds, not ${R8_DURATION:-10m}"
      exit 1
    }
    pprof_env=(DISPATCH_PPROF_PORT="$pprof_port")
    ;;
  *)
    echo "FAIL r8 R8_PROFILE is 0 or 1, not $profile"
    exit 1
    ;;
esac
status=0
mark "r8.sh: source $source_dir at $(git -C "$source_dir" rev-parse HEAD), main $R8_MAIN, head $R8_HEAD, scale ${R8_SCALE:-1}, now $now, head facts $head_facts, profile $profile, node ${NODE_NAME:-unknown}"
echo "RESULT r8 main=$R8_MAIN head=$R8_HEAD node=${NODE_NAME:-unknown} scale=${R8_SCALE:-1} rate=${R8_RATE:-0.26} duration=${R8_DURATION:-10m} cards=1000 ten_times=1 profile=$profile"

pids=()
cleanup() {
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  "$PGBIN/pg_ctl" --pgdata "$work/pg" --wait --mode fast stop >/dev/null 2>&1 || true
}
trap cleanup EXIT
"$PGBIN/initdb" --pgdata "$work/pg" --username postgres --auth=trust --encoding=UTF8 --no-sync >"$work/initdb.log"
"$PGBIN/pg_ctl" --pgdata "$work/pg" --log "$work/pg-server.log" --wait --timeout 300 --options "-p $port -k $work/sock \
  -c listen_addresses=127.0.0.1 -c max_connections=300 -c shared_buffers=${R8_SHARED_BUFFERS:-2GB} \
  -c logging_collector=on -c log_destination=jsonlog -c log_directory=$work/pglog \
  -c log_filename=postgres.log -c log_rotation_age=0 -c log_rotation_size=0 -c log_timezone=UTC \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c wal_level=minimal -c max_wal_senders=0 \
  -c max_wal_size=8GB -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c pg_textsearch.compress_segments=off" start
admin_url="postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable"
psql "$admin_url" -Atc 'select version()'
pg_log=$work/pglog/postgres.json

cd "$source_dir/packages/envoy"
go build -o "$work/bin/legionbench" ./internal/dispatch/legion/legionbench/cmd
go test -c -tags farm -o "$work/bin/legionbench.test" ./internal/dispatch/legion/legionbench
nats_version=$(awk '$1 == "github.com/nats-io/nats-server/v2" { print $2; exit }' go.mod)
if [ -z "$nats_version" ]; then
  echo "FAIL r8 packages/envoy/go.mod requires no github.com/nats-io/nats-server/v2, so no NATS server is built"
  exit 1
fi
go build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd
mark "built legionbench and natsd (nats-server $nats_version)"

tree_of() {
  local commit=$1 name=$2
  if [ "$(git -C "$source_dir" rev-parse HEAD)" = "$(git -C "$source_dir" rev-parse "$commit^{commit}")" ]; then
    echo "$source_dir"
    return
  fi
  if [ ! -d "$work/$name-src" ]; then
    git -C "$source_dir" worktree add --detach "$work/$name-src" "$commit" >&2
  fi
  echo "$work/$name-src"
}
main_tree=$(tree_of "$R8_MAIN" main)
head_tree=$(tree_of "$R8_HEAD" head)
(cd "$head_tree" && bun install --frozen-lockfile --ignore-scripts >"$work/bun-install.log" 2>&1) || {
  echo "FAIL r8 bun install at this head failed; the end of its log:"
  tail -n 40 "$work/bun-install.log"
  exit 1
}
mark "installed the probe's dependencies at $R8_HEAD"

server_pid=""
start_server() {
  local bin=$1 url=$2 log=$3 nats=${4:-} home=$work/home
  local nats_env=(DISPATCH_NATS_DISABLED=1)
  if [ -n "$nats" ]; then
    nats_env=(NATS_URLS="$nats" ENVOY_MACHINE_ID=dispatch-local)
  fi
  mkdir -p "$home"
  (cd "$home" && exec env -i PATH="$PATH" HOME="$home" XDG_CONFIG_HOME="$home" XDG_DATA_HOME="$home" \
    DATABASE_URL="$url" DISPATCH_AGENT_TOKEN="$token" DISPATCH_IDENTITY=header:X-Dispatch-User \
    DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$server_port" \
    DISPATCH_WEB_DIST="$work/web" "${nats_env[@]}" "${pprof_env[@]}" "$bin" >>"$log" 2>&1) &
  server_pid=$!
  pids+=("$server_pid")
  local started=$SECONDS
  until curl -fsS "http://127.0.0.1:$server_port/healthz" >/dev/null 2>&1; do
    if ! kill -0 "$server_pid" 2>/dev/null; then
      echo "FAIL r8 the server exited before it served; the end of $log:"
      tail -n 40 "$log"
      return 1
    fi
    if [ $((SECONDS - started)) -gt 900 ]; then
      echo "FAIL r8 the server did not serve within 900 s; the end of $log:"
      tail -n 40 "$log"
      return 1
    fi
    sleep 1
  done
  mark "server $server_pid serving after $((SECONDS - started)) s, logging to $log"
}

nats_pid=""
start_nats() {
  local name=$1 log=$work/nats-$1.log
  "$work/bin/natsd" -a 127.0.0.1 -envoy-stream -js -p "$nats_port" -m "$nats_monitor_port" -sd "$work/nats-$name" >"$log" 2>&1 &
  nats_pid=$!
  pids+=("$nats_pid")
  local started=$SECONDS
  until curl -fsS "http://127.0.0.1:$nats_monitor_port/healthz" >/dev/null 2>&1; do
    if ! kill -0 "$nats_pid" 2>/dev/null || [ $((SECONDS - started)) -gt 60 ]; then
      echo "FAIL r8 arm=$name the NATS server did not serve JetStream within 60 s; the end of $log:"
      tail -n 40 "$log"
      return 1
    fi
    sleep 1
  done
  until grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$log"; do
    if ! kill -0 "$nats_pid" 2>/dev/null || [ $((SECONDS - started)) -gt 60 ]; then
      echo "FAIL r8 arm=$name natsd did not provision ENVOY_NOTIFICATIONS within 60 s; the end of $log:"
      tail -n 40 "$log"
      return 1
    fi
    sleep 1
  done
  mark "natsd $nats_pid provisioned ENVOY_NOTIFICATIONS on nats://127.0.0.1:$nats_port after $((SECONDS - started)) s, its store $work/nats-$name, logging to $log"
}

stop_pid() {
  local pid=$1
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

standin_pid=""
stop_arm() {
  local pid
  for pid in "$server_pid" "$standin_pid" "$nats_pid"; do
    if [ -n "$pid" ]; then
      stop_pid "$pid"
    fi
  done
  server_pid="" standin_pid="" nats_pid=""
}

profile_window() {
  local name=$1 drive_log=$2
  until grep -q "^RESULT r8 arm=$name board cards=" "$drive_log"; do
    sleep 1
  done
  curl -fsS -o "$work/out/$name.cpu.pprof" "http://127.0.0.1:$pprof_port/debug/pprof/profile?seconds=$profile_seconds"
}

arm() {
  local rc=0
  arm_steps "$@" || rc=$?
  stop_arm
  mark "arm $1 exits $rc"
  return "$rc"
}

arm_steps() {
  local name=$1 commit=$2 tree=$3 facts=$4
  local bin=$work/bin/server-$name db=r8_$name
  local url="postgres://postgres@127.0.0.1:$port/$db?sslmode=disable"
  (cd "$tree/packages/envoy" && go build -ldflags "-X main.buildCommit=$commit" -o "$bin" ./cmd/dispatch) || {
    echo "FAIL r8 arm=$name the server did not build at $commit"
    return 1
  }
  mark "built $name's server at $commit"
  psql "$admin_url" -Atc "create database $db" || return 1
  start_server "$bin" "$url" "$work/server-$name-migrate.log" || return 1
  stop_pid "$server_pid"
  server_pid=""
  mark "migrated $db by $name's server"
  local temp_message_ids=0
  if [ "$(psql "$url" -Atc "select to_regclass('public.event_message_ids') is null")" = t ]; then
    psql "$url" -v ON_ERROR_STOP=1 -c "create table event_message_ids (event_id bigint primary key references events(id) on delete cascade, message_id_value uuid not null, message_id_form smallint check (message_id_form in (1, 2)))" || return 1
    temp_message_ids=1
  fi
  "$work/bin/legionbench" load -database "$url" -state-url "http://127.0.0.1:$standin_port" -ten-times \
    -scale "${R8_SCALE:-1}" -seed "${R8_SEED:-5577}" -now "$now" || return 1
  if [ "$temp_message_ids" = 1 ]; then
    psql "$url" -v ON_ERROR_STOP=1 -c "drop table event_message_ids" || return 1
  fi
  psql "$url" -Atc "select 'RESULT r8 arm=$name size database=' || pg_size_pretty(pg_database_size(current_database()))"
  "$work/bin/legionbench" standin -database "$url" -listen "127.0.0.1:$standin_port" >"$work/standin-$name.log" 2>&1 &
  standin_pid=$!
  pids+=("$standin_pid")
  local waited=0
  until grep -q '^STANDIN serving' "$work/standin-$name.log"; do
    if ! kill -0 "$standin_pid" 2>/dev/null || [ "$waited" -gt 300 ]; then
      echo "FAIL r8 arm=$name the stand-in did not serve; its log:"
      cat "$work/standin-$name.log"
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  sed 's/^/RESULT r8 arm='"$name"' /' "$work/standin-$name.log"
  start_nats "$name" || return 1
  start_server "$bin" "$url" "$work/server-$name.log" "nats://127.0.0.1:$nats_port" || return 1
  local facts_flags=()
  if [ "$facts" = 1 ]; then
    facts_flags=(-facts -pg-log "$pg_log")
  fi
  local rc=0 drive_log=$work/drive-$name.log profiler=""
  : >"$drive_log"
  if [ "$profile" = 1 ]; then
    profile_window "$name" "$drive_log" &
    profiler=$!
    pids+=("$profiler")
  fi
  "$work/bin/legionbench" drive -arm "$name" -url "http://127.0.0.1:$server_port" -token-file "$work/token" \
    -database "$url" -probe-dir "$head_tree/packages/dispatch" -server-log "$work/server-$name.log" \
    -out "$work/out" -rate "${R8_RATE:-0.26}" -duration "${R8_DURATION:-10m}" "${facts_flags[@]}" | tee "$drive_log" ||
    rc=${PIPESTATUS[0]}
  if [ -n "$profiler" ]; then
    if ! grep -q "^RESULT r8 arm=$name board cards=" "$drive_log"; then
      stop_pid "$profiler"
      mark "arm $name: the drive opened no window, so its server's CPU was not profiled"
    elif wait "$profiler" && [ -s "$work/out/$name.cpu.pprof" ]; then
      echo "RESULT r8 arm=$name cpu_profile=out/$name.cpu.pprof seconds=$profile_seconds bytes=$(wc -c <"$work/out/$name.cpu.pprof")"
    else
      mark "arm $name: the profile of its server's CPU over the window was not taken"
    fi
  fi
  if [ "$facts" = 1 ] && [ -s "$work/out/facts-read.json" ]; then
    LEGIONBENCH_DATABASE_URL="$url" LEGIONBENCH_FACTS_READ="$work/out/facts-read.json" \
      "$work/bin/legionbench.test" -test.run '^TestFarmBoardFactsRead$' -test.v -test.count=1 || rc=1
  fi
  return "$rc"
}

arm main "$R8_MAIN" "$main_tree" 0 || status=1
psql "$admin_url" -Atc 'drop database if exists r8_main' || true
arm head "$R8_HEAD" "$head_tree" "$head_facts" || status=1
if [ -s "$work/out/main-summary.json" ] && [ -s "$work/out/head-summary.json" ]; then
  "$work/bin/legionbench" compare -main "$work/out/main-summary.json" -head "$work/out/head-summary.json" || status=1
else
  echo "FAIL r8 an arm wrote no summary, so the two medians are not compared"
  status=1
fi
mark "r8.sh exits $status"
exit "$status"
