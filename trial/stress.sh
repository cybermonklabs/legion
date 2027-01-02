#!/usr/bin/env bash
d=$1 v=$2 seconds=$3 db=cj_stress_$2
base=$LEGION_TEST_PG_DSN
dsn=$(python3 -I -c "import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path='/'+sys.argv[2])))" "$base" "$db")
psql "$base" -qAtc "drop database if exists $db with (force)" -c "create database $db" 2>/dev/null
psql "$dsn" -qAt -v ON_ERROR_STOP=1 -f "$d/tables.sql" -c "begin" -f "$d/$v.sql" -c "commit" 2>&1 | grep -v WARNING
psql "$dsn" -qAtc "alter database $db set idle_in_transaction_session_timeout = '15s'"
pgbench "$dsn" -n -c 10 -j 2 -T "$seconds" --failures-detailed --max-tries=1 -f "$d/oldb.window.pgb@3" -f "$d/newb.window.pgb@3" -f "$d/oldb.bot.pgb@2" -f "$d/newb.bot.pgb@2" > "$d/stress.$v.out" 2>&1
echo "== $v"; grep -E 'number of transactions actually|number of failed|number of deadlock|latency average|ERROR|error|abort' "$d/stress.$v.out" | sort | uniq -c | sort -rn | cut -c1-170 | head -12
psql "$dsn" -qAtc "select 'deadlocks '||deadlocks from pg_stat_database where datname=current_database()" -c "with o as (select repo,head_sha,check_run_id,conclusion,title,posted_at,confirmed from merge_window_verdicts), k as (select repo,head_sha,check_run_id,conclusion,title,posted_at,confirmed from check_run_verdicts where check_name='merge-window') select 'verdicts '||count(*)||', apart '||count(*) filter (where o is null or k is null or o is distinct from k) from o full join k using (repo,head_sha)" -c "with o as (select id,regexp_replace(installation,'^mirrored:','') i,attempted_at,repo,head_sha,unresolved,creates_run,received_run_id,observe_after from merge_window_post_attempts), k as (select id,regexp_replace(installation,'^mirrored:','') i,attempted_at,repo,head_sha,unresolved,creates_run,received_run_id,observe_after from check_run_post_attempts where check_name='merge-window') select 'attempts '||count(*)||', apart '||count(*) filter (where o is null or k is null or o is distinct from k) from o full join k using (id)"
psql "$base" -qAtc "drop database if exists $db with (force)"
