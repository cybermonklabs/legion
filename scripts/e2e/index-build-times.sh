#!/usr/bin/env bash
# Times each new concurrent index build of the checkout on the tables above 100 MB, at production's sizes.
# The settings are those of indexBuildSettings in packages/envoy/internal/pgmigrate/lock.go.
set -uo pipefail
root=$(git rev-parse --show-toplevel) || exit 1
version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
# Production's rows on 2026-12-28. graph_tuples has 96708016, and a tenth of them stands for it.
declare -A rows=(
  [events]=6192924 [graph_nodes]=14178112 [graph_tuples]=9670802 [refs]=4055937 [block_refs]=3189749
  [check_results]=596792 [workflow_tuples]=2042022 [comment_block_refs]=2776554 [delivery_changes]=4404914
  [ci_merged_head_runs]=891991
)
tables=(check_results events refs block_refs comment_block_refs workflow_tuples delivery_changes ci_merged_head_runs graph_nodes graph_tuples)
# ROWS_DIVISOR makes a small trial of the script itself.
for table in "${tables[@]}"; do rows[$table]=$((rows[$table] / ${ROWS_DIVISOR:-1})); done
held=${HELD_SECONDS:-20}
# The operators build these before the release.
before=${BUILT_BEFORE:-graph_nodes_block_owner graph_tuples_block_owner events_repository_copy events_stack_lending}
# Other releases bring these too.
others=${OTHERS_BRING:-events_act_session events_user_agent_session events_message_copy events_undelivered_copy}
# The tables on which main's own builds run too, for comparison: of check_results and events.
main_tables=${MAIN_TABLES:-}
# Every concurrent build of main on these tables is older.
new_from=${NEW_FROM:-20261225000000}
work=$(mktemp -d) || exit 1
name=index_build_times_$$
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -qc "create database $name" || exit 1
url=$(python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' "$DATABASE_URL" "$name")
trap 'psql "$DATABASE_URL" -qc "drop database if exists $name with (force)"; rm -r -- "$work"' EXIT
db() { psql "$url" -v ON_ERROR_STOP=1 -qAt "$@"; }

db -c "select 'SETTING ' || name || ' ' || current_setting(name) from pg_settings
  where name in ('shared_buffers', 'maintenance_work_mem', 'fsync', 'max_wal_size', 'data_checksums')" || exit 1
SECONDS=0
settings=()
for table in "${tables[@]}"; do settings+=(-v "$table=${rows[$table]}"); done
db "${settings[@]}" <<'SQL' || exit 1
set statement_timeout = 0;
create extension btree_gin;
create table check_results (id uuid primary key default gen_random_uuid(), issue_key text not null, check_issue_key text not null,
  check_artifact_id uuid not null, check_block_id text not null, check_subject text not null, commit_sha text not null,
  commit_repo text, run text not null, observed text not null, actor jsonb not null, created_at timestamptz not null);
insert into check_results
select gen_random_uuid(), key, key, md5((n % 9000)::text)::uuid, 'c-' || n % 12, case when n % 5 = 0 then 'check/' || n % 9000 else '' end,
  md5(n::text) || left(md5(n::text), 8), case when n % 10 < 8 then 'cybermonklabs/' || (array['legion', 'Legion', 'evals', 'linux', 'infra'])[1 + n % 5] end,
  repeat(md5(n::text), 20), repeat(md5((n + 1)::text), 17), '{"kind": "session", "id": "session-of-a-tester"}',
  now() - n * interval '1 second'
from generate_series(1, :check_results) n, lateral (select 'P' || chr(65 + (n % 26)::int) || '-' || n % 11000) k (key);

create table events (id bigint primary key, issue_key text, seq integer not null, type text not null, actor jsonb not null,
  payload jsonb not null, created_at timestamptz not null, artifact_id uuid, published_destinations text[] not null, project_key text,
  target_project_keys text[], target_owner_required boolean, target_parties text[], source_rule_required boolean, words_unread boolean);
insert into events
select n, 'P' || chr(65 + (n % 26)::int) || '-' || n % 11000, (n / 11000)::int,
  case when n % 100 < 22 then 'message.created' when n % 100 < 40 then 'comment.created' when n % 100 < 44 then 'ask.opened'
    when n % 100 < 47 then 'ask.answered' when n % 100 < 62 then 'issue.updated' when n % 100 < 66 then 'issue.created'
    when n % 100 < 68 then 'issue.closed' when n % 100 < 80 then 'artifact.version' when n % 100 < 90 then 'user_agent_state.updated'
    when n % 100 < 93 then 'message.delivery' when n % 100 < 95 then 'issue.claimed'
    else (array['issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed', 'deploy.written',
      'deploy.recorded', 'merge_window.stack_lending_changed', 'merge_bot.group_recorded', 'role.undelivered'])[1 + n / 100 % 8] end,
  jsonb_build_object('kind', case when n % 7 = 0 then 'user' else 'session' end, 'id', 'actor-' || n % 5000)
    || case when n % 7 = 0 and n % 3 = 0 then jsonb_build_object('act', jsonb_build_object('session', 'session-' || n % 5000)) else '{}' end,
  jsonb_build_object('id', md5(n::text)::uuid, 'message_id', md5((n / 2)::text)::uuid, 'number', n % 47000, 'repo', 'cybermonklabs/legion',
    'commit', md5(n::text) || left(md5(n::text), 8), 'session_id', 'session-' || n % 5000, 'status', 'todo', 'state', 'failed',
    'role', 'planner', 'event_id', n, 'lending', jsonb_build_array(jsonb_build_object('lower', n % 47000, 'lender', n % 47000 + 1)),
    'words', repeat(md5(n::text), 12)),
  now() - n * interval '1 second', null, array['notifications.issue.' || n % 11000], 'P' || chr(65 + (n % 26)::int)
from generate_series(1, :events) n;

create table refs (from_kind text not null, from_id text not null, to_kind text not null, to_id text not null, kind text not null, created_at timestamptz not null, padding text);
insert into refs
select (array['block', 'block', 'block', 'comment_block', 'ask_block', 'message_block', 'issue', 'comment', 'session', 'artifact'])[1 + n % 10],
  md5((n % 90000)::text)::uuid || '#' || n, 'issue', 'P' || chr(65 + (n % 26)::int) || '-' || n % 11000, 'mentions', now(), repeat('x', 222)
from generate_series(1, :refs) n;

create table block_refs (artifact_id uuid not null, block_id text not null, to_kind text not null, to_id text not null, kind text not null, created_at timestamptz not null, padding text);
insert into block_refs
select md5((n % 90000)::text)::uuid, n::text, (array['issue', 'session', 'block', 'requirement'])[1 + n % 4], md5((n % 400000)::text)::uuid || '#' || n % 300, 'mentions', now(), repeat('x', 188)
from generate_series(1, :block_refs) n;

create table comment_block_refs (comment_id uuid not null, block_id text not null, to_kind text not null, to_id text not null, kind text not null, created_at timestamptz not null, padding text);
insert into comment_block_refs
select md5((n / 6)::text)::uuid, 'c', (array['issue', 'session', 'block', 'requirement'])[1 + n % 4], 'P' || chr(65 + (n % 26)::int) || '-' || n % 11000 || '#' || n, 'mentions', now(), repeat('x', 69)
from generate_series(1, :comment_block_refs) n;

create table workflow_tuples (seq bigint not null, from_kind text not null, from_id text not null, kind text not null, to_kind text not null, to_id text not null, at timestamptz not null, padding text);
insert into workflow_tuples
select n, 'session', md5((n % 5000)::text), 'recorded', (array['block', 'comment_block', 'issue', 'value'])[1 + n % 4], md5((n % 90000)::text)::uuid || '#' || n, now(), repeat('x', 101)
from generate_series(1, :workflow_tuples) n;

create table delivery_changes (seq bigint not null, at timestamptz not null, kind text not null, ref text, padding text);
insert into delivery_changes
select n, now(), (array['pull_request', 'run', 'run_job', 'check'])[1 + n % 4], case when n % 4 = 0 then (n % 47000)::text else (30000000000 + n / 7)::text end, repeat('x', 15)
from generate_series(1, :delivery_changes) n;

create table ci_merged_head_runs (repo text not null, head_sha text not null, name text not null, url text not null, pull_request integer not null, padding text);
insert into ci_merged_head_runs
select 'cybermonklabs/legion', md5((n / 60)::text) || left(md5((n / 60)::text), 8), 'test / ' || n % 60, 'https://github.com/cybermonklabs/legion/runs/' || n, n / 60, repeat('x', 160)
from generate_series(1, :ci_merged_head_runs) n;

create table graph_nodes (kind text not null, id text not null, supertag text not null, attributes jsonb not null, made_at timestamptz not null, project_key text, padding text);
insert into graph_nodes
select case when n % 20000 = 0 then 'role' else (array['block', 'block', 'block', 'comment_block', 'ask_block', 'message_block', 'issue', 'comment', 'session', 'value'])[1 + n % 10] end,
  case when n % 20000 = 0 then 'legion-infra-' || n || '-planner' else md5((n % 90000)::text)::uuid || '#' || n end, 'paragraph', '{"state": "live"}', now(),
  'P' || chr(65 + (n % 26)::int), repeat('x', 362)
from generate_series(1, :graph_nodes) n;

create table graph_tuples (seq bigint not null, from_kind text not null, from_id text not null, kind text not null, to_kind text not null, to_id text not null, at timestamptz not null, padding text);
insert into graph_tuples
select n, 'block', md5((n % 90000)::text)::uuid || '#' || n, 'state', (array['block', 'comment_block', 'value', 'value', 'issue'])[1 + n % 5], md5((n % 400000)::text)::uuid || '#' || n % 300, now(), repeat('x', 322)
from generate_series(1, :graph_tuples) n;
SQL
for table in "${tables[@]}"; do db -c 'set statement_timeout = 0' -c "vacuum analyze $table" || exit 1; done
echo "LOADED in $SECONDS s"
db -c "select format('TABLE %s: %s rows, %s MB, %s bytes a row', relname, reltuples::bigint, pg_relation_size(oid) / 1048576, pg_relation_size(oid) / greatest(reltuples::bigint, 1))
  from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' order by pg_relation_size(oid) desc" || exit 1
for table in "${tables[@]}"; do
  db -v table="$table" <<'SQL' || exit 1
set statement_timeout = 0;
set max_parallel_workers_per_gather = 0;
select clock_timestamp() as began \gset
select count(*) as counted from (select * from :"table" offset 0) t where t.* is not null or true \gset
select format('SCAN one read of %s: %s s', :'table', round(extract(epoch from clock_timestamp() - :'began'::timestamptz), 1));
SQL
done

python3 - "$root/packages/envoy/internal/dispatch/store/migrations" "$new_from" "$before" "$others" "$main_tables" "${tables[@]}" >"$work/builds.tsv" <<'PY' || exit 1
import pathlib, re, sys
folder, new_from, before, others, main_tables, *tables = sys.argv[1:]
for path in sorted(pathlib.Path(folder).glob('*.up.sql')):
    sql = ' '.join(l for l in path.read_text().splitlines() if not l.lstrip().startswith('--'))
    build = re.search(r'create (?:unique )?index concurrently (?:if not exists )?(\w+)\s+on (?:public\.)?(\w+)', sql, re.I)
    if build and build[2] in tables:
        version = path.name.split('_')[0]
        side = 'new' if len(version) == 14 and version >= new_from else 'main'
        if side == 'main' and build[2] not in main_tables.split():
            continue
        if build[1] in before.split():
            side = 'before'
        if build[1] in others.split():
            side = 'others'
        print(side, build[2], build[1], path, sep='\t')
PY
[ -s "$work/builds.tsv" ] || { echo "the checkout holds no concurrent build on these tables"; exit 1; }

build() { # <index> <migration file>
  db -v index="$1" -v file="$2" <<'SQL'
set client_min_messages = error;
set maintenance_work_mem = '1GB';
set max_parallel_maintenance_workers = 0;
set statement_timeout = 0;
set lock_timeout = '5min';
select clock_timestamp() as began \gset
\i :file
select format(E'%s\t%s', round(extract(epoch from clock_timestamp() - :'began'::timestamptz), 1),
  round(pg_relation_size(indexrelid) / 1048576.0, 1)) from pg_index where indexrelid = :'index'::regclass and indisvalid;
SQL
}
status=0
printf 'BUILD\tside\ttable\tindex\tseconds\tMB\n'
while IFS=$'\t' read -r side table index file; do
  if took=$(build "$index" "$file" 2>"$work/error") && [ -n "$took" ]; then
    printf 'BUILD\t%s\t%s\t%s\t%s\n' "$side" "$table" "$index" "$took" | tee -a "$work/took.tsv"
  else
    printf 'BUILD\t%s\t%s\t%s\tFAILED: %s\n' "$side" "$table" "$index" "$(tr '\n' ' ' <"$work/error")"
    status=1
  fi
done <"$work/builds.tsv"
awk -F'\t' '{ k = $2 "\t" $3; n[k]++; s[k] += $5; if ($2 == "new") { all += $5; builds++ } }
  END { for (k in n) printf "SUM\t%s\t%d builds\t%.1f s\n", k, n[k], s[k]
        printf "SUM\tnew\tevery table here\t%d builds\t%.1f s\n", builds, all }' "$work/took.tsv" | sort

IFS=$'\t' read -r _ table index file < <(awk -F'\t' '$1 == "new" && $2 == "check_results"' "$work/builds.tsv")
if [ -n "${index:-}" ]; then
  db -c "drop index concurrently $index" || exit 1
  db -v held="$held" <<'SQL' >/dev/null &
set application_name = 'holds an older snapshot';
set statement_timeout = 0;
begin isolation level repeatable read;
select count(*) from pg_class;
select pg_sleep(:held);
commit;
SQL
  until [ "$(db -c "select count(*) from pg_stat_activity where application_name = 'holds an older snapshot' and query like '%pg_sleep%' and backend_xmin is not null")" = 1 ]; do
    kill -0 $! 2>/dev/null || { echo "the older transaction ended before the build began"; exit 1; }
    sleep 0.2
  done
  took=$(build "$index" "$file") || status=1
  printf 'WAIT\t%s beside a transaction open for %s s\t%s\n' "$index" "$held" "$took"
  wait
fi
[ -z "${LEGION_E2E_CASE_RECEIPTS:-}" ] || echo built >>"$LEGION_E2E_CASE_RECEIPTS"
exit "$status"
