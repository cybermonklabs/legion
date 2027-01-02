#!/usr/bin/env bash
d=$1 v=$2 db=cj_trial_$2
base=$LEGION_TEST_PG_DSN
dsn=$(python3 -I -c "import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path='/'+sys.argv[2])))" "$base" "$db")
psql "$base" -qAtc "drop database if exists $db with (force)" -c "create database $db" 2>/dev/null
psql "$dsn" -qAt -v ON_ERROR_STOP=1 -f "$d/tables.sql" -c "begin" -f "$d/$v.sql" -c "commit" 2>&1 | grep -v WARNING
psql "$dsn" -qAtc "alter database $db set idle_in_transaction_session_timeout = '15s'"
echo "== $v: the older build's confirmation, 1.3 s between its two statements"
psql "$dsn" -qAt <<'SQL' 2>&1 | grep -v -E 'server closed|This probably|before or while|connection to' | cut -c1-150
begin;
insert into merge_window_verdicts values ('o/q','h',12,'failure','Held','',now(),true) on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, confirmed=excluded.confirmed;
select 'journal locks held after the insert: '||count(*)||', limit '||current_setting('idle_in_transaction_session_timeout') from pg_locks where pid=pg_backend_pid() and locktype='advisory';
\! sleep 1.3
update merge_window_post_attempts set unresolved=false where id=1;
select 'journal locks held after the update: '||count(*) from pg_locks where pid=pg_backend_pid() and locktype='advisory';
commit;
begin;
update merge_window_post_attempts set observe_after=null where id=1;
select 'the next transaction holds '||count(*)||' journal lock, limit '||current_setting('idle_in_transaction_session_timeout') from pg_locks where pid=pg_backend_pid() and locktype='advisory';
commit;
begin;
insert into check_run_verdicts(repo,head_sha,check_name,check_run_id,conclusion,title,posted_at) values ('o/q','h','merge-window',13,'success','Free',now()) on conflict (repo,head_sha,check_name) do update set check_run_id=excluded.check_run_id;
select 'this build''s insert holds '||count(*)||' journal lock' from pg_locks where pid=pg_backend_pid() and locktype='advisory';
rollback;
SQL
psql "$dsn" -qAtc "select 'stored: run '||coalesce(max(check_run_id)::text,'none')||' in the old table, '||(select coalesce(max(check_run_id)::text,'none') from check_run_verdicts where check_name='merge-window')||' in the new; attempt unresolved: '||(select string_agg(unresolved::text,',') from merge_window_post_attempts)||' / '||(select string_agg(unresolved::text,',') from check_run_post_attempts) from merge_window_verdicts"
psql "$base" -qAtc "drop database if exists $db with (force)"
