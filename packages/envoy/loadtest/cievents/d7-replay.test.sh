#!/usr/bin/env bash
# Run with DISPATCH_TEST_DATABASE_URL set to the test PostgreSQL server (CREATE DATABASE rights).
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
base=${DISPATCH_TEST_DATABASE_URL:?use a disposable test PostgreSQL server}
work=$(mktemp -d)
source_db=ci_repair_$$
restore_db=ci_repair_replay_test_$$
created=()
cleanup() {
  for db in "${created[@]}"; do
    PGDATABASE="$base" psql -Xq -v ON_ERROR_STOP=1 -c "DROP DATABASE $db" || :
  done
  for name in timeout missing complete; do
    rm -f -- "$work/$name/d7-replay/"* "$work/$name/"*.txt "$work/$name/seed.json"
    rmdir "$work/$name/d7-replay" "$work/$name" 2>/dev/null || :
  done
  rm -f -- "$work/fault/pg_dump"
  rmdir "$work/fault" "$work" 2>/dev/null || :
}
trap cleanup EXIT
url_of() {
  python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' "$base" "$1"
}
for db in "$source_db" "$restore_db"; do
  PGDATABASE="$base" psql -Xq -v ON_ERROR_STOP=1 -c "CREATE DATABASE $db"
  created+=("$db")
done
source_url=$(url_of "$source_db")
restore_url=$(url_of "$restore_db")
PGDATABASE="$source_url" psql -Xq -v ON_ERROR_STOP=1 <<'SQL'
create table ci_repair_dirty (id bigint generated always as identity, repo_lower text, head_sha text);
insert into ci_repair_dirty (repo_lower, head_sha) values ('synthetic/repo', 'a'), ('synthetic/repo', 'a'), ('synthetic/repo', 'b');
create table ci_repair_frontier (id bigint generated always as identity, need int);
insert into ci_repair_frontier (need) values (10);
create table ci_repair_frontier_waits (w bigint, g bigint);
insert into ci_repair_frontier_waits values (600000000, 120000000);
create table ci_check_runs (check_run_id bigint);
insert into ci_check_runs values (917);
create table ci_event_gaps (id bigint generated always as identity);
create table unrelated_sensitive_data (payload text);
insert into unrelated_sensitive_data values ('must-not-be-archived');
do $$
declare
    t text;
begin
    foreach t in array array['ci_check_suites', 'ci_workflow_runs', 'ci_workflow_jobs', 'ci_commit_statuses',
        'pull_request_heads', 'pull_request_former_heads', 'ci_receipt_debts', 'applied_deliveries', 'ci_event_held',
        'ci_event_positions', 'ci_event_parked', 'ci_lane_controls', 'ci_lane_covers', 'ci_repair_frontier_refreshed'] loop
        execute format('create table %I (id bigint)', t);
    end loop;
end
$$;
SQL

for name in timeout missing complete; do
  mkdir "$work/$name"
  printf '%s\n' '{}' > "$work/$name/seed.json"
  printf '%s\n' 'fixture-only' > "$work/$name/dispatch-revision.txt"
  printf '%s\n' 'fixture-only' > "$work/$name/listener-revision.txt"
done
mkdir "$work/fault"
# Negative controls first: an injected deadline and a producer that reports success
# without emitting any archive must both be distinguished from replayable evidence.
for fault in timeout missing; do
  if [ "$fault" = timeout ]; then code=124; else code=0; fi
  printf '#!/bin/sh\nexit %s\n' "$code" > "$work/fault/pg_dump"
  chmod +x "$work/fault/pg_dump"
  if PATH="$work/fault:$PATH" PGDATABASE="$source_url" bash "$here/d7-replay.sh" "$work/$fault" "$source_db" 37; then
    echo "FAIL: $fault capture reported success" >&2
    exit 1
  fi
  replay=$work/$fault/d7-replay
  grep -Fxq $'state\t'"$fault" "$replay/status.tsv"
  grep -Fxq $'original_exit\t37' "$replay/status.tsv"
  [ ! -e "$replay/facts.dump" ]
done

PGDATABASE="$source_url" bash "$here/d7-replay.sh" "$work/complete" "$source_db" 37
replay=$work/complete/d7-replay
grep -Fxq $'state\tcomplete' "$replay/status.tsv"
grep -Fxq $'original_exit\t37' "$replay/status.tsv"
jq -e '.picked_marks == 3 and .picked_distinct_heads == 2 and .first_mark_id == 1 and .last_mark_id == 3 and .stored_waits.w == 600000000' "$replay/cohort.json"
(cd "$replay" && sha256sum -c dumps.sha256)
pg_restore --exit-on-error --no-owner --no-privileges --section=pre-data -d "$restore_url" "$replay/schema.dump"
pg_restore --exit-on-error --no-owner --no-privileges -d "$restore_url" "$replay/facts.dump"
pg_restore --exit-on-error --no-owner --no-privileges --section=post-data -d "$restore_url" "$replay/schema.dump"
restored=$(PGDATABASE="$restore_url" psql -XqAt -v ON_ERROR_STOP=1 -c "select (select check_run_id from ci_check_runs), (select count(*) from ci_repair_dirty), (select need from ci_repair_frontier), (select w from ci_repair_frontier_waits), (select count(*) from unrelated_sensitive_data)")
[ "$restored" = '917|3|10|600000000|0' ] || { printf 'FAIL: restored facts and excluded-data counts: %s\n' "$restored" >&2; exit 1; }
echo 'PASS: failed archive controls and the restored synthetic replay cohort'
