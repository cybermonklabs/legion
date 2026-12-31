#!/usr/bin/env bash
# If this test fails because it is brittle, delete it.
set -euo pipefail
exec </dev/null

dsn=${LEGION_TEST_PG_DSN:-}
[[ $dsn =~ ^postgres(ql)?://([^:@/]+):([^@/]*)@([^:/?]+):([0-9]+)/ ]] || {
  printf 'FAIL: LEGION_TEST_PG_DSN is not a postgres://user:password@host:port/ URL; run this through its Bazel target, whose postgres service sets it\n' >&2
  exit 1
}
pg_user=${BASH_REMATCH[2]} pg_password=${BASH_REMATCH[3]} pg_host=${BASH_REMATCH[4]} pg_port=${BASH_REMATCH[5]}
readonly pg_user pg_password pg_host pg_port

test_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/vm-sql-test.XXXXXX")
holders=()
cleanup() {
  local pid name
  for pid in "${holders[@]}"; do kill "$pid" 2>/dev/null || true; done
  admin_psql -c "select pg_terminate_backend(pid) from pg_stat_activity where application_name = 'vm_sql_hold'" >/dev/null 2>&1 || true
  if declare -p names >/dev/null 2>&1; then
    for name in "${names[@]}"; do drop_db "$name" >/dev/null 2>&1 || true; done
  fi
  if declare -p test_role >/dev/null 2>&1; then
    admin_psql -v "role=$test_role" -f - <<<'drop role if exists :"role"' >/dev/null 2>&1 || true
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

# shellcheck source=packages/envoy/loadtest/vm/vm.sh
source "$test_dir/vm.sh"

RUN_DIR=$tmp/run
mkdir -p "$RUN_DIR"
printf '\\set database vm_sql_psqlrc\n\\set template vm_sql_psqlrc\n' >"$tmp/psqlrc"
export PSQLRC=$tmp/psqlrc
# shellcheck disable=SC2034 # read by vm.sh's db_free and db_wait_free
DB_FREE_SECONDS=0 DB_FREE_POLL_SECONDS=1 DB_TERMINATED_SECONDS=10

CONFIG=$tmp/deployment.json
jq -n --arg host "$pg_host" --arg port "$pg_port" --arg user "$pg_user" --arg password "$pg_password" \
  '{cloudsql: {host: $host, port: $port, user: $user, password: $password, sslmode: "disable"}}' >"$CONFIG"
cfg_load

failures=0
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  failures=$((failures + 1))
}
passed() { ((failures > $1)) || printf 'PASS: %s\n' "$2"; }

admin_psql() {
  PGPASSWORD=$pg_password psql "postgres://$pg_user@$pg_host:$pg_port/postgres?sslmode=disable" \
    -X -w -qAt -v ON_ERROR_STOP=1 "$@"
}
databases() { admin_psql -c 'select datname from pg_database order by datname'; }
holds() { databases | grep -Fxq -- "$1"; }
sessions_on() {
  admin_psql -c "select datname from pg_stat_activity where datname is not null and pid <> pg_backend_pid() and backend_type = 'client backend'" |
    grep -Fxc -- "$1" || true
}
make_db() { admin_psql -v "database=$1" -f - <<<'create database :"database"'; }
drop_db() { admin_psql -v "database=$1" -f - <<<'set client_min_messages = warning; drop database if exists :"database" with (force)'; }
psql_on() {
  local database=$1
  shift
  PGPASSWORD=$pg_password PGDATABASE=$database psql -h "$pg_host" -p "$pg_port" -U "$pg_user" -X -w -qAt -v ON_ERROR_STOP=1 "$@"
}

hold() {
  local waited=0
  PGAPPNAME=vm_sql_hold psql_on "$1" -c 'select pg_sleep(600)' >/dev/null 2>&1 &
  holders+=("$!")
  until [ "$(sessions_on "$1")" = 1 ]; do
    ((waited < 20)) || { fail "no session on the database '$1' after 20 s: the test holds none to read"; exit 1; }
    sleep 1
    waited=$((waited + 1))
  done
}

walsenders_on() { admin_psql -v "database=$1" -f - <<<"select count(*) from pg_stat_activity where datname = :'database' and backend_type = 'walsender'"; }
hold_walsender() {
  local waited=0
  PGAPPNAME=vm_sql_hold psql_on "$1" replication=database -c 'select pg_sleep(600)' >/dev/null 2>&1 &
  holders+=("$!")
  until [ "$(walsenders_on "$1")" = 1 ]; do
    ((waited < 20)) || { fail "no walsender on the database '$1' after 20 s: the test holds none to read"; exit 1; }
    sleep 1
    waited=$((waited + 1))
  done
}
end_walsenders() {
  local waited=0
  admin_psql -v "database=$1" -f - <<<"select pg_terminate_backend(pid) from pg_stat_activity where datname = :'database' and backend_type = 'walsender'" >/dev/null
  until [ "$(walsenders_on "$1")" = 0 ]; do
    ((waited < 20)) || { fail "the walsender on the database '$1' was still there 20 s after its end"; exit 1; }
    sleep 1
    waited=$((waited + 1))
  done
}

outcome() {
  rc=0
  ("$@") 2>"$tmp/said" || rc=$?
  said=$(<"$tmp/said")
  said=${said//$'\n'/ }
}

readonly plain=vm_sql_plain
readonly quote="it's"
readonly dquote='say "hi"'
readonly test_backslash='back\slash'
readonly escaped="a\\'b"
readonly renamed="back\\slash's \"x\""
readonly created='new "one"'
readonly copied="copy\\'of \"y\""
readonly probe_any="nosuch' or datname = '$plain"
readonly probe_escape="nosuch\\'' or datname = '$plain"
readonly percent='vm_sql_pct%41'
readonly percent_decoded=vm_sql_pctA
readonly role_db=$'vm_sql d/?#@%41 \xc3\xa9'
readonly names=("$plain" "$quote" "$dquote" "$test_backslash" "$escaped" "$renamed" "$created" "$copied" "$probe_any" "$percent" "$percent_decoded" "$role_db")
readonly utf8=$'\xc3\xa9'

mark=$failures
chars=$(LC_ALL=C.UTF-8 && printf '%s' "${#utf8}")
if [ "$chars" != 1 ]; then
  fail "under LC_ALL=C.UTF-8 the shell read the 2 bytes of U+00E9 as $chars characters, want 1, so this check cannot see a pg_url_escape that depends on the locale"
else
  got=$(LC_ALL=C.UTF-8 && pg_url_tail "$utf8")
  [ "$got" = "$pg_host:$pg_port/%C3%A9?sslmode=disable" ] ||
    fail "under LC_ALL=C.UTF-8 pg_url_tail wrote the database U+00E9 as [$got], want [$pg_host:$pg_port/%C3%A9?sslmode=disable]"
fi
passed "$mark" "pg_url_tail writes each byte of a UTF-8 database name under a UTF-8 locale"

readonly test_role='vm_sql u@'
readonly role_password=$'p@ss/w:rd?#[]%41 it\'s "q" a\\b'
admin_psql -v "role=$test_role" -v "password=$role_password" -f - <<<"set client_min_messages = warning; drop role if exists :\"role\"; create role :\"role\" login password :'password'"
drop_db "$role_db"
make_db "$role_db"
jq --arg user "$test_role" --arg password "$role_password" --arg database "$role_db" --arg port "$pg_port" \
  '.cloudsql.user = $user | .cloudsql.password = $password | .cloudsql.database = $database | .ports.proxy = $port' "$CONFIG" >"$tmp/role.json"
CONFIG=$tmp/role.json
cfg_load

mark=$failures
readonly role_want="$role_db|$test_role" role_query="select current_database() || '|' || current_user"
got=$(psql_at "$role_db" "$role_query" 2>&1) || true
[ "$got" = "$role_want" ] || fail "psql_at '$role_db' as the user '$test_role' read [${got//$'\n'/ }], want [$role_want]"
got=$(PGPASSWORD="" PGPASSFILE=/dev/null psql "$(pg_url "$role_db")" -X -w -qAt -c "$role_query" 2>&1) || true
[ "$got" = "$role_want" ] || fail "the URL of pg_url '$role_db' for the user '$test_role' read [${got//$'\n'/ }], want [$role_want]"
env_url=$(container_env dispatch 2>/dev/null | sed -n 's/^DATABASE_URL=//p')
got=$(PGPASSWORD="" PGPASSFILE=/dev/null psql "${env_url/@127.0.0.1:/@$pg_host:}" -X -w -qAt -c "$role_query" 2>&1) || true
[ "$got" = "$role_want" ] ||
  fail "the DATABASE_URL of container_env dispatch, for the user '$test_role' and the database '$role_db', read [${got//$'\n'/ }], want [$role_want]"
passed "$mark" "psql_at, pg_url and the DATABASE_URL of the Dispatch container connect as the user they name, with its password, to the database they name"

mark=$failures
got=$(export PGPASSWORD=vm_sql_not_the_password && psql_at postgres 'select current_user' 2>&1) || true
[ "$got" = "$test_role" ] ||
  fail "psql_at with PGPASSWORD set to another password connected as [${got//$'\n'/ }], want '$test_role': PGPASSWORD overrode the password of the deployment file"
passed "$mark" "psql_at takes the password of the deployment file over PGPASSWORD"

CONFIG=$tmp/deployment.json
cfg_load

arm() {
  local setting=$1 name probe before after want mark got
  if [ "$setting" = off ]; then export PGOPTIONS='-c standard_conforming_strings=off'; else export PGOPTIONS=''; fi
  [ "$(admin_psql -c 'show standard_conforming_strings')" = "$setting" ] ||
    { fail "PGOPTIONS did not turn standard_conforming_strings $setting, so this arm reads nothing"; return; }
  for name in "${names[@]}"; do drop_db "$name"; done
  for name in "$plain" "$quote" "$dquote" "$test_backslash" "$escaped" "$percent" "$percent_decoded"; do make_db "$name"; done

  mark=$failures
  got=$(psql_at postgres "select :'database' || ' ' || :'template'" "database=$plain" "template=$quote") || true
  [ "$got" = "$plain $quote" ] ||
    fail "$setting: psql_at read the variables database and template as [$got], want [$plain $quote]: a startup file of psql set them"
  passed "$mark" "$setting: psql_at reads no startup file"

  mark=$failures
  for name in "$percent" "$dquote" "$escaped"; do
    got=$(psql_at "$name" 'select current_database()' 2>&1) || true
    [ "$got" = "$name" ] || fail "$setting: psql_at '$name' read from the database [${got//$'\n'/ }], want '$name'"
    got=$(psql "$(pg_url "$name")" -X -w -qAt -c 'select current_database()' 2>&1) || true
    [ "$got" = "$name" ] || fail "$setting: the URL of pg_url '$name' led psql to the database [${got//$'\n'/ }], want '$name'"
  done
  passed "$mark" "$setting: psql_at and pg_url connect to the database they name"

  mark=$failures
  for name in "$quote" "$dquote" "$test_backslash" "$escaped"; do
    outcome db_exists "$name"
    ((rc == 0)) || fail "$setting: db_exists '$name' answered $rc, want 0 (it exists): ${said:-no error}"
  done
  for probe in "$probe_any" "$probe_escape"; do
    outcome db_exists "$probe"
    [[ $rc == 1 && -z $said ]] || fail "$setting: db_exists '$probe' answered $rc, want 1 (no such database) and no error: ${said:-no error}"
  done
  passed "$mark" "$setting: db_exists answers for the database it names"

  mark=$failures
  hold "$plain"
  hold "$escaped"
  hold_walsender "$escaped"
  db_sessions "$escaped" || true
  [ "$DB_SESSIONS_SEEN" = 1 ] || fail "$setting: db_sessions '$escaped' saw $DB_SESSIONS_SEEN sessions, want 1: the client session, and not the walsender on it"
  end_walsenders "$escaped"
  for probe in "$probe_any" "$probe_escape"; do
    db_sessions "$probe" || true
    [ "$DB_SESSIONS_SEEN" = 0 ] || fail "$setting: db_sessions '$probe' saw $DB_SESSIONS_SEEN sessions, want 0 (no such database)"
  done
  passed "$mark" "$setting: db_sessions counts the sessions on the database it names"

  mark=$failures
  for probe in "$probe_any" "$probe_escape"; do
    outcome db_free "$probe"
    [ "$(sessions_on "$plain")" = 1 ] || {
      fail "$setting: db_free '$probe' ended the session on the database $plain: ${said:-no error}"
      hold "$plain"
    }
  done
  outcome db_free "$escaped"
  [ "$(sessions_on "$escaped")" = 0 ] || fail "$setting: db_free '$escaped' left $(sessions_on "$escaped") sessions on it, want 0: ${said:-no error}"
  [ "$(sessions_on "$plain")" = 1 ] || {
    fail "$setting: db_free '$escaped' ended the session on the database $plain: ${said:-no error}"
    hold "$plain"
  }
  make_db "$probe_any"
  hold "$probe_any"
  outcome db_free "$probe_any"
  [ "$(sessions_on "$probe_any")" = 0 ] || fail "$setting: db_free '$probe_any' left $(sessions_on "$probe_any") sessions on it, want 0: ${said:-no error}"
  [ "$(sessions_on "$plain")" = 1 ] || fail "$setting: db_free '$probe_any' ended the session on the database $plain: ${said:-no error}"
  passed "$mark" "$setting: db_free ends the sessions on the database it names and no others"

  mark=$failures
  for name in "$quote" "$dquote"; do
    before=$(databases)
    outcome db_drop "$name"
    after=$(databases)
    want=$(grep -Fxv -- "$name" <<<"$before")
    [[ $rc == 0 && $after == "$want" ]] ||
      fail "$setting: db_drop '$name' answered $rc and left the databases [${after//$'\n'/, }], want [${want//$'\n'/, }]: ${said:-no error}"
  done
  passed "$mark" "$setting: db_drop drops the database it names and no other"

  mark=$failures
  outcome db_rename "$test_backslash" "$renamed"
  { ((rc == 0)) && ! holds "$test_backslash" && holds "$renamed"; } ||
    fail "$setting: db_rename '$test_backslash' '$renamed' answered $rc and left [$(databases | tr '\n' ',')]: ${said:-no error}"
  passed "$mark" "$setting: db_rename renames the database it names to the name it is given"

  mark=$failures
  outcome db_create "$created"
  { ((rc == 0)) && holds "$created"; } || fail "$setting: db_create '$created' answered $rc and made no such database: ${said:-no error}"
  passed "$mark" "$setting: db_create makes the database it names"

  mark=$failures
  psql_on "$created" -c 'create table vm_sql_marker ()' ||
    fail "$setting: making the table vm_sql_marker in the database '$created' failed, so db_create_from has no template table to copy"
  outcome db_create_from "$copied" "$created"
  { ((rc == 0)) && holds "$copied"; } ||
    fail "$setting: db_create_from '$copied' '$created' answered $rc and made no such database: ${said:-no error}"
  if ((rc == 0)); then
    got=$(psql_on "$copied" -c "select count(*) from pg_class where relname = 'vm_sql_marker'") || got=""
    [ "$got" = 1 ] || fail "$setting: db_create_from '$copied' '$created' made a database without the template's table vm_sql_marker"
  fi
  passed "$mark" "$setting: db_create_from makes the database it names from the template it names"

  for name in "${names[@]}"; do drop_db "$name"; done
}

arm on
arm off
((failures == 0)) || { printf '%d checks failed\n' "$failures" >&2; exit 1; }
