#!/usr/bin/env bash
# corpus-copy-probe.sh against a real PostgreSQL 18 with pg_textsearch preloaded: the postgres
# service's server, LEGION_TEST_PG_DSN. Each case uses a database of its own and drops it after.
#
# (a) A copy whose migrations already created pg_textsearch, as 20261208053027 does on every
#     current export night, with a bm25 index that depends on it, as a copy's search indexes do:
#     the probe reports the extension's version, and leaves the extension, that index and no probe
#     index behind. A bare CREATE EXTENSION fails here, and so does a DROP EXTENSION.
# (b) A database with no extension: the probe reports it and leaves no extension behind.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
probe="$here/corpus-copy-probe.sh"
server=${LEGION_TEST_PG_DSN:?the postgres service sets LEGION_TEST_PG_DSN}
psql_path=$(command -v psql) || { echo 'FAIL: no psql on PATH' >&2; exit 1; }
pg_bin=$(dirname -- "$psql_path")
databases=()
cleanup() {
  local database
  for database in "${databases[@]}"; do
    psql "$server" -XqAt -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\"" >/dev/null 2>&1 || true
  done
  [[ -z ${stderr_file:-} ]] || rm -f -- "$stderr_file"
}
trap cleanup EXIT

case_name=
fail() { echo "FAIL: $case_name${1:+: $1}" >&2; exit 1; }
pass() { echo "PASS: $case_name"; }

# url_of DATABASE: the server's URL with its database replaced, keeping its query.
url_of() {
  local base=${server%%\?*}
  printf '%s/%s%s' "${base%/*}" "$1" "${server#"$base"}"
}

new_database() {
  local database="corpus_copy_probe_$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"
  psql "$server" -XqAt -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null
  databases+=("$database")
  url_of "$database"
}

sql() { psql "$1" -XqAt -v ON_ERROR_STOP=1 -c "$2" 2>/dev/null; }

# probe URL: runs the probe, keeping its stdout (the report line corpus-copy.sh appends to its
# report) apart from its stderr (psql's NOTICEs, and any error), which a failure message quotes.
stderr_file=$(mktemp)
probe_report() {
  report=$("$probe" "$pg_bin" "$1" 2>"$stderr_file") || fail "the probe exited non-zero: $(<"$stderr_file")"
}

case_name='where a migration created pg_textsearch and a bm25 index depends on it, the probe reports and leaves both'
url=$(new_database)
sql "$url" "create extension if not exists pg_textsearch;
  create table public.issues (key text primary key, title text not null);
  insert into public.issues values ('ACME-1', 'Pump house readings');
  create index issues_title_bm25 on public.issues using bm25 (title) with (text_config = 'english');" >/dev/null
probe_report "$url"
[[ $(jq -r 'select(.kind == "textsearch") | .version' <<<"$report") == 1.5.1 ]] || fail "report: $report"
[[ $(sql "$url" "select count(*) from pg_extension where extname = 'pg_textsearch'") == 1 ]] || fail 'the extension is gone'
[[ $(sql "$url" "select count(*) from pg_class where relname = 'issues_title_bm25'") == 1 ]] || fail "the copy's own bm25 index is gone"
[[ $(sql "$url" "select count(*) from pg_class where relname = 'copy_run_probe_bm25'") == 0 ]] || fail 'the probe left its index'
pass

case_name='on a database without pg_textsearch, the probe reports it and leaves no extension'
url=$(new_database)
sql "$url" "create table public.issues (key text primary key, title text not null);
  insert into public.issues values ('ACME-1', 'Pump house readings');" >/dev/null
probe_report "$url"
[[ $(jq -r 'select(.kind == "textsearch") | .version' <<<"$report") == 1.5.1 ]] || fail "report: $report"
[[ $(sql "$url" "select count(*) from pg_extension where extname = 'pg_textsearch'") == 0 ]] || fail 'the probe left the extension'
pass
