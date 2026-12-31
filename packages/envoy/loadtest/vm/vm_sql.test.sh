#!/usr/bin/env bash
# If this test fails because it is brittle, delete it.
#
# vm.sh's database helpers name a database by the deployment file's cloudsql.database or
# cloudsql.template, which the operator writes and nothing in vm.sh checks. Each helper runs here,
# unchanged, against a real server (the postgres service, LEGION_TEST_PG_DSN), once with
# standard_conforming_strings on and once with it off (PGOPTIONS). The names hold a quote, a double
# quote, a backslash, or a backslash before a quote, and two probes would also name the database
# vm_sql_plain if a helper wrote them into its statement as they stand, the second only where the
# server reads a backslash as an escape. Each helper must act on the database it is given and on
# no other. What the test reads back -- the databases and the sessions on each -- it reads with
# statements that hold no name, and compares the names here.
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
  local pid
  for pid in "${holders[@]}"; do kill "$pid" 2>/dev/null || true; done
  rm -rf -- "$tmp"
}
trap cleanup EXIT

# shellcheck source=packages/envoy/loadtest/vm/vm.sh
source "$test_dir/vm.sh"

RUN_DIR=$tmp/run
mkdir -p "$RUN_DIR"
# db_free ends the sessions at once, and waits up to 10 s for them to go.
# shellcheck disable=SC2034 # read by vm.sh's db_free and db_wait_free
DB_FREE_SECONDS=0 DB_FREE_POLL_SECONDS=1 DB_TERMINATED_SECONDS=10

# The instance is the postgres service: vm.sh reads its address and its credentials from the
# deployment file in these two, and every statement is vm.sh's own.
pg_url_bare() { printf 'postgres://%s@%s:%s/%s?sslmode=disable\n' "$pg_user" "$pg_host" "$pg_port" "$1"; }
pg_passfile() {
  local path
  path=$(mktemp "$RUN_DIR/.pgpass.XXXXXX")
  printf '*:*:*:%s:%s\n' "$(pg_passfile_field "$pg_user")" "$(pg_passfile_field "$pg_password")" >"$path"
  printf '%s\n' "$path"
}

failures=0
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  failures=$((failures + 1))
}
# passed MARK WHAT: says WHAT passed when no check failed since failures read MARK.
passed() { ((failures > $1)) || printf 'PASS: %s\n' "$2"; }

admin_psql() {
  PGPASSWORD=$pg_password psql "postgres://$pg_user@$pg_host:$pg_port/postgres?sslmode=disable" \
    -X -w -qAt -v ON_ERROR_STOP=1 "$@"
}
databases() { admin_psql -c 'select datname from pg_database order by datname'; }
holds() { databases | grep -Fxq -- "$1"; }
sessions_on() {
  admin_psql -c 'select datname from pg_stat_activity where datname is not null and pid <> pg_backend_pid()' |
    grep -Fxc -- "$1" || true
}
make_db() { admin_psql -v "database=$1" -f - <<<'create database :"database"'; }
drop_db() { admin_psql -v "database=$1" -f - <<<'set client_min_messages = warning; drop database if exists :"database" with (force)'; }

# hold DATABASE: a session on DATABASE until the test ends or a helper ends it.
hold() {
  local waited=0
  PGPASSWORD=$pg_password PGDATABASE=$1 psql -h "$pg_host" -p "$pg_port" -U "$pg_user" -X -w -qAt \
    -c 'select pg_sleep(600)' >/dev/null 2>&1 &
  holders+=("$!")
  until [ "$(sessions_on "$1")" = 1 ]; do
    ((waited < 20)) || { fail "no session on the database '$1' after 20 s: the test holds none to read"; exit 1; }
    sleep 1
    waited=$((waited + 1))
  done
}

# outcome NAME ARG...: runs vm.sh's NAME in a subshell, so that its die ends only that; rc is its
# status and said its standard error, on one line.
outcome() {
  rc=0
  ("$@") 2>"$tmp/said" || rc=$?
  said=$(<"$tmp/said")
  said=${said//$'\n'/ }
}

readonly plain=vm_sql_plain
readonly quote="it's"
readonly dquote='say "hi"'
readonly backslash='back\slash'
readonly escaped="a\\'b"
readonly renamed="back\\slash's"
readonly created='new "one"'
readonly copied="copy\\'of"
readonly probe_any="nosuch' or datname = '$plain"
readonly probe_escape="nosuch\\'' or datname = '$plain"
readonly names=("$plain" "$quote" "$dquote" "$backslash" "$escaped" "$renamed" "$created" "$copied")

arm() {
  local setting=$1 name probe before after want mark
  if [ "$setting" = off ]; then export PGOPTIONS='-c standard_conforming_strings=off'; else export PGOPTIONS=''; fi
  [ "$(admin_psql -c 'show standard_conforming_strings')" = "$setting" ] ||
    { fail "PGOPTIONS did not turn standard_conforming_strings $setting, so this arm reads nothing"; return; }
  for name in "${names[@]}"; do drop_db "$name"; done
  for name in "$plain" "$quote" "$dquote" "$backslash" "$escaped"; do make_db "$name"; done

  mark=$failures
  for name in "$quote" "$dquote" "$backslash" "$escaped"; do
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
  db_sessions "$escaped" || true
  [ "$DB_SESSIONS_SEEN" = 1 ] || fail "$setting: db_sessions '$escaped' saw $DB_SESSIONS_SEEN sessions, want 1"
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
  passed "$mark" "$setting: db_free ends the sessions on the database it names and no others"

  mark=$failures
  before=$(databases)
  outcome db_drop "$quote"
  after=$(databases)
  want=$(grep -Fxv -- "$quote" <<<"$before")
  [[ $rc == 0 && $after == "$want" ]] ||
    fail "$setting: db_drop '$quote' answered $rc and left the databases [${after//$'\n'/, }], want [${want//$'\n'/, }]: ${said:-no error}"
  passed "$mark" "$setting: db_drop drops the database it names and no other"

  mark=$failures
  outcome db_rename "$backslash" "$renamed"
  { ((rc == 0)) && ! holds "$backslash" && holds "$renamed"; } ||
    fail "$setting: db_rename '$backslash' '$renamed' answered $rc and left [$(databases | tr '\n' ',')]: ${said:-no error}"
  passed "$mark" "$setting: db_rename renames the database it names to the name it is given"

  mark=$failures
  outcome db_create "$created"
  { ((rc == 0)) && holds "$created"; } || fail "$setting: db_create '$created' answered $rc and made no such database: ${said:-no error}"
  passed "$mark" "$setting: db_create makes the database it names"

  mark=$failures
  outcome db_create_from "$copied" "$created"
  { ((rc == 0)) && holds "$copied"; } ||
    fail "$setting: db_create_from '$copied' '$created' answered $rc and made no such database: ${said:-no error}"
  passed "$mark" "$setting: db_create_from makes the database it names from the template it names"

  for name in "${names[@]}"; do drop_db "$name"; done
}

arm on
arm off
((failures == 0)) || { printf '%d checks failed\n' "$failures" >&2; exit 1; }
