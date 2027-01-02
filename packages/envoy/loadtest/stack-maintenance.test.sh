#!/usr/bin/env bash
# shellcheck disable=SC2329
set -euo pipefail

loadtest=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
self=$loadtest/${BASH_SOURCE[0]##*/}
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
: "${PGBIN:?the postgresql test tool sets PGBIN}"
[[ ${LEGION_TEST_PG_DSN:-} =~ ^postgres://postgres:([^@]+)@127\.0\.0\.1:([0-9]+)/postgres\?sslmode=disable$ ]] ||
  fail 'LEGION_TEST_PG_DSN does not name the postgres test service'
password=${BASH_REMATCH[1]}
postgres_port=${BASH_REMATCH[2]}
seed_sha=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
role_timeout="do \$\$
begin
  execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');
end
\$\$;"
setting_query="select current_setting('statement_timeout'), source,
  (select array_to_string(setconfig, ',') from pg_db_role_setting
    where setdatabase = (select oid from pg_database where datname = current_database())
      and setrole = (select oid from pg_roles where rolname = current_user))
  from pg_settings where name = 'statement_timeout'"
work=
databases=()
dispatch_role=false
prepare_pid=
blocker_pid=

superuser_psql() {
  local db=$1
  shift
  "$PGBIN/psql" -X -qAt -v ON_ERROR_STOP=1 "postgres://postgres:$password@127.0.0.1:$postgres_port/$db?sslmode=disable" "$@"
}
admin() { superuser_psql postgres -c "$1"; }

cleanup() {
  local status=$? db log
  trap - EXIT
  set +e
  if ((status != 0)); then
    for log in "$work"/*/*.log; do
      [ -f "$log" ] || continue
      printf '\n%s:\n' "$log" >&2
      cat -- "$log" >&2
    done
  fi
  for db in "${databases[@]}"; do
    admin "select pg_terminate_backend(pid) from pg_stat_activity where datname = '$db'" >/dev/null 2>&1
  done
  [ -z "$prepare_pid" ] || { kill -KILL -- "-$prepare_pid" 2>/dev/null; wait "$prepare_pid" 2>/dev/null; }
  [ -z "$blocker_pid" ] || { kill "$blocker_pid" 2>/dev/null; wait "$blocker_pid" 2>/dev/null; }
  for db in "${databases[@]}"; do
    admin "drop database if exists $db with (force)" >/dev/null 2>&1
  done
  ! "$dispatch_role" || admin 'drop role if exists dispatch' >/dev/null 2>&1
  rm -rf -- "$work"
  exit "$status"
}

if [ "${1:-}" = __prepare ]; then
  : "${LOADTEST_ROOT:?a preparation run takes LOADTEST_ROOT from the test}"
else
  work=$(mktemp -d)
  trap cleanup EXIT
  export LOADTEST_ROOT=$work/stack
fi
export LOADTEST_PG_BINDIR=$PGBIN
unset LOADTEST_SRC LOADTEST_DISPATCH_SRC LOADTEST_DISPATCH_ENV LOADTEST_PREPARE_DISPATCH_ENV
unset LOADTEST_PG_DIRECT LOADTEST_ENVOY_RTT LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_DIE_FILE
# shellcheck source=packages/envoy/loadtest/stack.sh
# shellcheck disable=SC1091
source "$loadtest/stack.sh"

await() {
  local query=$1 why=$2 deadline=$((SECONDS + 8))
  until [ "$(admin "$query")" = t ]; do
    if [ -n "$prepare_pid" ] && ! kill -0 "$prepare_pid" 2>/dev/null; then
      fail "the maintenance command ended before $why"
    fi
    ((SECONDS < deadline)) || fail "timed out waiting for $why"
    sleep 0.01
  done
}

apply_role_default() {
  local db=$1 setting
  psql_db "$db" -c "$role_timeout"
  setting=$(superuser_psql "$db" -c "$setting_query")
  [ "$setting" = '30s|database user|statement_timeout=30s' ] || fail "the migration's role setting reads $setting"
  printf 'migrated role setting of %s: %s\n' "$db" "$setting"
  sql "$db" "alter role current_user in database $db set statement_timeout = '200ms'" >/dev/null
  setting=$(superuser_psql "$db" -c "$setting_query")
  [ "$setting" = '200ms|database user|statement_timeout=200ms' ] || fail "the shortened role setting reads $setting"
  printf 'shortened role setting of %s: %s\n' "$db" "$setting"
}

assert_ordinary_bound() {
  local db=$1 status=0 setting check
  setting=$(superuser_psql "$db" -c "$setting_query")
  [ "$setting" = '200ms|database user|statement_timeout=200ms' ] || fail "the ordinary role setting changed to $setting"
  check=$(superuser_psql "$db" -c 'show client_connection_check_interval')
  [ "$check" = 0 ] || fail "an ordinary session reads client_connection_check_interval $check"
  superuser_psql "$db" -v VERBOSITY=verbose -c 'select pg_sleep(1)' >"$case_dir/ordinary.log" 2>&1 || status=$?
  ((status != 0)) || fail 'an ordinary query outlived the role timeout'
  grep -q '57014: canceling statement due to statement timeout' "$case_dir/ordinary.log" ||
    fail 'the ordinary query did not end with 57014 at the role timeout'
  printf 'ordinary session of %s: %s, client_connection_check_interval %s; pg_sleep(1) exit %s\n' "$db" "$setting" "$check" "$status"
}

start_blocker() {
  mkfifo -- "$case_dir/blocker.sql"
  exec 7<>"$case_dir/blocker.sql"
  superuser_psql "$test_db" -f "$case_dir/blocker.sql" >"$case_dir/blocker.log" 2>&1 7>&- &
  blocker_pid=$!
  probe_oid=$(superuser_psql "$test_db" -c "select 'public.maintenance_probe'::regclass::oid")
  printf '%s\n' 'set statement_timeout = 0;' 'begin;' \
    'lock table public.maintenance_probe in share update exclusive mode;' >&7
  await "select exists (select from pg_locks
    where pid in (select pid from pg_stat_activity where datname = '$test_db' and state = 'idle in transaction')
      and database = (select oid from pg_database where datname = '$test_db')
      and relation = $probe_oid and mode = 'ShareUpdateExclusiveLock' and granted)" 'the blocker to hold its lock'
  printf 'blocker holds SHARE UPDATE EXCLUSIVE on %s.maintenance_probe\n' "$test_db"
}

release_blocker() {
  printf 'commit;\n\\q\n' >&7
  exec 7>&-
  wait "$blocker_pid" || fail 'the blocker did not commit'
  blocker_pid=
  rm -f -- "$case_dir/blocker.sql"
}

await_maintenance_blocked() {
  await "select exists (select from pg_stat_activity a join pg_locks l on l.pid = a.pid
    where a.datname = '$test_db' and a.query = 'vacuum analyze' and a.state = 'active'
      and a.wait_event_type = 'Lock' and not l.granted and l.mode = 'ShareUpdateExclusiveLock'
      and l.database = (select oid from pg_database where datname = '$test_db') and l.relation = $probe_oid
      and clock_timestamp() - a.query_start > interval '600 milliseconds')" "VACUUM to wait 600ms behind the lock"
  backend=$(admin "select pid from pg_stat_activity where datname = '$test_db' and query = 'vacuum analyze' and state = 'active'")
  [[ $backend =~ ^[0-9]+$ ]] || fail "no single maintenance backend: '$backend'"
  printf 'VACUUM backend %s waited past the 200ms role timeout behind the lock\n' "$backend"
}

await_backend_gone_under_lock() {
  await "select not exists (select from pg_stat_activity where pid = $backend)" "VACUUM backend $backend to end"
  if [ -z "$blocker_pid" ] || ! kill -0 "$blocker_pid" 2>/dev/null; then
    fail "the blocker ended before VACUUM backend $backend did"
  fi
  printf 'VACUUM backend %s ended while the blocker still held the lock\n' "$backend"
}

running() { [ "$1" = postgres ]; }
stop_one() { :; }
start_nats() { :; }
start_listener() { :; }
loadgen() {
  if [[ $* == "seed-finish -pg postgres://"*"/dispatch_replay_"*"?sslmode=disable -only search_upkeep" ]]; then return 0; fi
  [ "$*" = "replay-creator-sql -seed-dump-sha256 $seed_sha" ] || fail "unexpected loadgen command: $*"
  printf "select json_build_object('ran', true, 'seed_dump_sha256', '%s', 'project', 'LINUX', 'person', 'person-seed', 'events_changed', 1)\n" "$seed_sha"
}
start_dispatch() {
  [ "$3" = "$test_db" ] || fail "unexpected preparation database: $3"
  apply_role_default "$3"
  sql "$3" 'update public.schema_migrations set version = 20261224031500' >/dev/null
  [ "$mode" = sql-error ] || return 0
  psql_db "$3" <<'SQL'
create function public.maintenance_expression(integer) returns integer
  language plpgsql immutable as $$ begin return $1; end $$;
create index maintenance_expression_idx on public.maintenance_probe (public.maintenance_expression(value));
create or replace function public.maintenance_expression(integer) returns integer
  language plpgsql immutable as $$ begin raise exception 'maintenance analyze failure'; end $$;
SQL
}
wait_quiet() {
  # shellcheck disable=SC2034 # cmd_replay_prepare records QUIET_SECONDS.
  QUIET_SECONDS=0
  : >"$case_dir/ready"
  local proceed
  IFS= read -r proceed <"$case_dir/proceed"
  [ "$proceed" = go ] || fail "unexpected barrier release '$proceed'"
}

if [ "${1:-}" = __prepare ]; then
  REPLAY_SEED_DB=${MAINTENANCE_SEED_DB:?}
  case_dir=${MAINTENANCE_CASE_DIR:?}
  test_db=${MAINTENANCE_DB:?}
  mode=${MAINTENANCE_MODE:?}
  cmd_replay_prepare
  exit
fi

mkdir -p -- "$BIN" "$LOGS" "$ROOT/tmp" "$STACK_HOME" "$REPLAY_DIR"
printf '127.0.0.1:%s:*:postgres:%s\n' "$postgres_port" "$password" >"$STACK_HOME/.pgpass"
chmod 600 -- "$STACK_HOME/.pgpass"
jq -n --argjson port "$postgres_port" '{ports: {postgres: $port}}' >"$STACK"
for binary in loadgen envoy-dispatch nats-server envoy-listener; do
  printf '#!/bin/sh\nexit 99\n' >"$BIN/$binary"
  chmod +x -- "$BIN/$binary"
done
REPLAY_SEED_DB=loadtest_maintenance_$(random_hex 6)
databases+=("$REPLAY_SEED_DB")
sql postgres "create database $REPLAY_SEED_DB" >/dev/null
psql_db "$REPLAY_SEED_DB" <<'SQL'
create table public.schema_migrations (version bigint not null);
insert into public.schema_migrations values (1);
create table public.maintenance_probe (value integer) with (autovacuum_enabled = false);
insert into public.maintenance_probe select generate_series(1, 16);
SQL
jq -n --arg sha "$seed_sha" \
  '{migration: 1, seed_dump_sha256: $sha, dump_checksum_verified: true, check_passed: true}' >"$REPLAY_DIR/seed-restored.json"

case_control() {
  case_dir=$work/control
  mkdir -p -- "$case_dir"
  test_db=${REPLAY_SEED_DB}_control
  databases+=("$test_db")
  sql postgres "create database $test_db template $REPLAY_SEED_DB" >/dev/null
  apply_role_default "$test_db"
  start_blocker
  local status=0 session
  superuser_psql "$test_db" -v VERBOSITY=verbose -c 'vacuum analyze' >"$case_dir/control.log" 2>&1 || status=$?
  ((status != 0)) || fail 'VACUUM through the ordinary session outlived the role timeout'
  grep -q '57014: canceling statement due to statement timeout' "$case_dir/control.log" ||
    fail 'VACUUM through the ordinary session did not end with 57014'
  printf 'VACUUM through the ordinary session behind the lock: exit %s; its output:\n' "$status"
  cat -- "$case_dir/control.log"
  release_blocker
  session=$(psql_db "$test_db" -At -c "select current_setting('statement_timeout'), source from pg_settings where name = 'statement_timeout'")
  [ "$session" = '0|client' ] || fail "stack.sh's psql session reads statement_timeout|source '$session', not PGOPTIONS' 0"
  printf "stack.sh's psql session of %s: statement_timeout|source = %s\n" "$test_db" "$session"
  session=$(maintenance_sql "$test_db" "select current_setting('statement_timeout'),
    current_setting('client_connection_check_interval'), source from pg_settings where name = 'statement_timeout'")
  [ "$session" = '0|1s|session' ] || fail "the maintenance session reads $session"
  printf 'maintenance session of %s: statement_timeout|client_connection_check_interval|source = %s\n' "$test_db" "$session"
  assert_ordinary_bound "$test_db"
  printf 'PASS: control\n'
}

case_prepared() {
  mode=$1
  case_dir=$work/$mode
  mkdir -p -- "$case_dir"
  mkfifo -- "$case_dir/proceed"
  local sha rec status=0 deadline
  printf '#!/bin/sh\n# %s/%s\nexit 99\n' "$work" "$mode" >"$BIN/envoy-dispatch"
  sha=$(sha256_of "$BIN/envoy-dispatch")
  test_db=dispatch_replay_${sha:0:16}
  rec=$REPLAY_DIR/prepared/${sha:0:16}.json
  databases+=("$test_db")
  jq -n --arg sha "$sha" '{dispatch_commit: "maintenance-fixture", dispatch_binary_sha256: $sha,
    newest_migration: 20261224031500, migrations: [1, 20261224031500]}' >"$BIN/envoy-dispatch.json"
  MAINTENANCE_SEED_DB=$REPLAY_SEED_DB MAINTENANCE_CASE_DIR=$case_dir MAINTENANCE_DB=$test_db MAINTENANCE_MODE=$mode \
    setsid env --default-signal=INT bash "$self" __prepare >"$case_dir/prepare.log" 2>&1 &
  prepare_pid=$!
  deadline=$((SECONDS + 8))
  until [ -f "$case_dir/ready" ]; do
    kill -0 "$prepare_pid" 2>/dev/null || fail 'replay-prepare ended before its finalization'
    ((SECONDS < deadline)) || fail 'replay-prepare did not reach its finalization'
    sleep 0.01
  done
  if [ "$mode" != sql-error ]; then start_blocker; fi
  printf 'go\n' >"$case_dir/proceed"
  if [ "$mode" != sql-error ]; then
    await_maintenance_blocked
    [ ! -e "$rec" ] || fail 'replay-prepare wrote its receipt before maintenance finished'
    case $mode in
      success) release_blocker ;;
      cancel) [ "$(admin "select pg_cancel_backend($backend)")" = t ] || fail "pg_cancel_backend($backend) was refused" ;;
      interrupt) kill -INT -- "-$prepare_pid" ;;
      terminate) kill -TERM -- "-$prepare_pid" ;;
    esac
  fi
  wait "$prepare_pid" || status=$?
  prepare_pid=
  printf '%s: replay-prepare exit %s; its output:\n' "$mode" "$status"
  cat -- "$case_dir/prepare.log"
  if [ "$mode" = success ]; then
    ((status == 0)) || fail 'replay-prepare failed after the lock was released'
    jq -e --arg key "${sha:0:16}" --arg sha "$sha" --arg seed "$seed_sha" \
      '.key == $key and .dispatch_binary_sha256 == $sha and .dispatch_commit == "maintenance-fixture" and
       .seed_dump_sha256 == $seed and .migration_before == 1 and .migration_after == 20261224031500 and
       .fixture_preparation == {ran: true, seed_dump_sha256: $seed, project: "LINUX", person: "person-seed", events_changed: 1} and
       .quiet_wait_seconds == 0 and
       (.prepare_seconds | type) == "number" and (.backfill_wait_seconds | type) == "number" and
       (.created_at | type) == "string" and .last_used_at == .created_at' "$rec" >/dev/null ||
      fail "replay-prepare's receipt is incomplete: $(cat -- "$rec" 2>&1)"
    printf 'receipt %s\n' "$(jq -c . "$rec")"
  else
    ((status != 0)) || fail "replay-prepare passed despite the $mode of its maintenance"
    [ ! -e "$rec" ] || fail "replay-prepare left a receipt after the $mode of its maintenance"
    printf '%s: no receipt at %s\n' "$mode" "$rec"
    case $mode in
      sql-error)
        grep -q 'ERROR:  maintenance analyze failure' "$case_dir/prepare.log" ||
          fail 'ANALYZE did not end with the raised SQL error'
        ;;
      cancel | interrupt)
        grep -q 'ERROR:  canceling statement due to user request' "$case_dir/prepare.log" ||
          fail "VACUUM did not end with the $mode's cancellation"
        ;;
      terminate) ((status == 143)) || fail "the launcher ended with exit $status, not SIGTERM's 143" ;;
    esac
    if [ "$mode" != sql-error ]; then
      await_backend_gone_under_lock
      release_blocker
    fi
  fi
  await "select not exists (select from pg_stat_activity
    where datname = '$test_db' and backend_type = 'client backend')" "every session of $test_db to end"
  assert_ordinary_bound "$test_db"
  printf 'PASS: %s\n' "$mode"
}

case_cluster() {
  case_dir=$work/cluster
  test_db=${REPLAY_SEED_DB}_cluster
  mkdir -p -- "$case_dir/bin"
  [ "$(admin "select count(*) from pg_roles where rolname = 'dispatch'")" = 0 ] ||
    fail 'the server already has a role dispatch; run this test on a PostgreSQL server of its own'
  local dispatch_password
  dispatch_password=$(random_hex 12)
  admin "create role dispatch login password '$dispatch_password'" >/dev/null
  dispatch_role=true
  databases+=("$test_db")
  admin "create database $test_db owner dispatch" >/dev/null
  printf '127.0.0.1:%s:*:dispatch:%s\n' "$postgres_port" "$dispatch_password" >"$case_dir/dispatch.pgpass"
  chmod 600 -- "$case_dir/dispatch.pgpass"
  cat >"$case_dir/bin/kubectl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = -n ] || { echo "kubectl: a call without -n: $*" >&2; exit 2; }
shift 2
case "$*" in
  'get configmap dispatch-loadtest-lock --ignore-not-found -o json')
    printf '{"data":{"run":"%s"}}\n' "$MAINTENANCE_RUN"
    ;;
  'exec -i postgres-0 -c postgres -- sh -c '*' loadtest-exec-start '* | 'exec postgres-0 -c postgres -- sh -c '*' loadtest-exec-look '*)
    [ "$2" != -i ] || set -- exec "${@:3}"
    shift 5
    exec env PGHOST=127.0.0.1 "PGPORT=$MAINTENANCE_PGPORT" "PGPASSFILE=$MAINTENANCE_PGPASS" "PATH=$PGBIN:$PATH" \
      "$1" "$2" "${3/'/work /tmp /dev/shm'/"$MAINTENANCE_POD"}" "${@:4}"
    ;;
  'exec postgres-0 -c postgres -- env PGOPTIONS='*' psql '*)
    shift 5
    options=$2
    shift 3
    setsid env PGHOST=127.0.0.1 "PGPORT=$MAINTENANCE_PGPORT" "PGPASSFILE=$MAINTENANCE_PGPASS" "$options" "$PGBIN/psql" "$@"
    ;;
  *) echo "kubectl: unexpected call: $*" >&2; exit 2 ;;
esac
BASH
  chmod +x -- "$case_dir/bin/kubectl"
  (cluster_checks)
  printf 'PASS: cluster\n'
}

server_psql() {
  local db=$1
  shift
  PGPASSFILE=$case_dir/dispatch.pgpass "$PGBIN/psql" -X -qAt -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$postgres_port" -U dispatch -d "$db" "$@"
}

cluster_checks() {
  export PATH=$case_dir/bin:$PATH MAINTENANCE_RUN=lt-20261226t000000-abcd
  export MAINTENANCE_PGPORT=$postgres_port MAINTENANCE_PGPASS=$case_dir/dispatch.pgpass MAINTENANCE_POD=$case_dir/pod
  mkdir -p -- "$MAINTENANCE_POD"
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  # shellcheck disable=SC1091
  source "$loadtest/cluster/cluster.sh"
  # shellcheck disable=SC2034 # cluster.sh reads NS, RUN and EXEC_LOOK_SECONDS.
  NS=maintenance RUN=$MAINTENANCE_RUN EXEC_LOOK_SECONDS=1
  local status setting session
  psql_write "$test_db" "create table public.maintenance_probe (value integer) with (autovacuum_enabled = false);
    insert into public.maintenance_probe select generate_series(1, 16)" >/dev/null
  psql_write "$test_db" "$role_timeout" >/dev/null
  setting=$(server_psql "$test_db" -c "$setting_query")
  [ "$setting" = '30s|database user|statement_timeout=30s' ] || fail "the migration's role setting for dispatch reads $setting"
  printf 'migrated role setting of dispatch in %s: %s\n' "$test_db" "$setting"
  psql_write "$test_db" "alter role current_user in database $test_db set statement_timeout = '200ms'" >/dev/null
  setting=$(server_psql "$test_db" -c "$setting_query")
  [ "$setting" = '200ms|database user|statement_timeout=200ms' ] || fail "the shortened role setting for dispatch reads $setting"
  printf 'shortened role setting of dispatch in %s: %s\n' "$test_db" "$setting"
  session=$(psql_at "$test_db" "select current_setting('statement_timeout'), source from pg_settings where name = 'statement_timeout'")
  [ "$session" = '0|client' ] || fail "the Postgres pod's psql of cluster.sh (psql_at, psql_write) reads statement_timeout|source '$session', not PGOPTIONS' 0"
  printf "cluster.sh's pod psql session: statement_timeout|source = %s\n" "$session"

  start_blocker
  status=0
  server_psql "$test_db" -c 'vacuum analyze' >"$case_dir/control.log" 2>&1 || status=$?
  ((status != 0)) || fail "VACUUM in a session of the server's role outlived the role timeout"
  grep -q 'ERROR:  canceling statement due to statement timeout' "$case_dir/control.log" ||
    fail "VACUUM in a session of the server's role did not end at the role timeout"
  printf "VACUUM behind the lock in a session of the server's role: exit %s, statement timeout\n" "$status"
  release_blocker

  session=$(psql_maintenance "$test_db" "select current_setting('statement_timeout'), source from pg_settings where name = 'statement_timeout'")
  [ "$session" = $'SET\n1h|session' ] || fail "the cluster maintenance session reads '$session', not PG_MAINTENANCE_SECONDS' 3600 s bound"
  printf 'cluster maintenance session: statement_timeout|source = %s (PG_MAINTENANCE_SECONDS=%s)\n' "${session#SET$'\n'}" "$PG_MAINTENANCE_SECONDS"

  start_blocker
  psql_maintenance "$test_db" 'vacuum analyze' >"$case_dir/success.log" 2>&1 7>&- &
  prepare_pid=$!
  await_maintenance_blocked
  release_blocker
  status=0
  wait "$prepare_pid" || status=$?
  prepare_pid=
  ((status == 0)) || fail "cluster psql_maintenance failed after the lock was released (exit $status)"
  printf 'cluster psql_maintenance VACUUM finished after release: exit 0\n'

  start_blocker
  PG_MAINTENANCE_SECONDS=4 psql_maintenance "$test_db" 'vacuum analyze' >"$case_dir/bound.log" 2>&1 7>&- &
  prepare_pid=$!
  await_maintenance_blocked
  status=0
  wait "$prepare_pid" || status=$?
  prepare_pid=
  ((status != 0)) || fail 'cluster psql_maintenance outlived its 4 s statement bound'
  grep -q 'ERROR:  canceling statement due to statement timeout' "$case_dir/bound.log" ||
    fail 'cluster psql_maintenance did not end at its 4 s statement bound'
  printf 'cluster psql_maintenance under a 4 s statement bound: exit %s\n' "$status"
  await_backend_gone_under_lock
  release_blocker

  await "select not exists (select from pg_stat_activity
    where datname = '$test_db' and backend_type = 'client backend')" "every session of $test_db to end"
  setting=$(server_psql "$test_db" -c "$setting_query")
  [ "$setting" = '200ms|database user|statement_timeout=200ms' ] || fail "the ordinary role setting for dispatch changed to $setting"
  status=0
  server_psql "$test_db" -c 'select pg_sleep(1)' >"$case_dir/ordinary.log" 2>&1 || status=$?
  ((status != 0)) || fail "a query in a session of the server's role outlived the role timeout"
  grep -q 'ERROR:  canceling statement due to statement timeout' "$case_dir/ordinary.log" ||
    fail "the query in a session of the server's role did not end at the role timeout"
  printf "session of the server's role in %s: %s; pg_sleep(1) exit %s\n" "$test_db" "$setting" "$status"
}

prepared_cases() {
  case_control
  for mode in success sql-error cancel interrupt terminate; do case_prepared "$mode"; done
}

case ${1:-all} in
  all)
    prepared_cases
    case_cluster
    ;;
  prepared) prepared_cases ;;
  control) case_control ;;
  success | sql-error | cancel | interrupt | terminate) case_prepared "$1" ;;
  cluster) case_cluster ;;
  *) fail "unknown case: $1" ;;
esac
