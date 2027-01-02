#!/usr/bin/env bash
d=$1 v=$2 db=cj_trial_$2
base=$LEGION_TEST_PG_DSN
dsn=$(python3 -I -c "import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path='/'+sys.argv[2])))" "$base" "$db")
psql "$base" -qAtc "drop database if exists $db with (force)" -c "create database $db" 2>/dev/null
psql "$dsn" -qAt -v ON_ERROR_STOP=1 -f "$d/tables.sql" -c "begin" -f "$d/$v.sql" -c "commit" || exit 1
psql "$dsn" -qAtc "alter database $db set idle_in_transaction_session_timeout = '15s'"
echo "== $v: the older build's confirmation, 1.3 s between its two statements"
psql "$dsn" -qAt <<'SQL' 2>&1 | cut -c1-150
begin;
insert into merge_window_verdicts values ('o/q','h',12,'failure','Held','',now(),true) on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, confirmed=excluded.confirmed;
\! sleep 1.3
update merge_window_post_attempts set unresolved=false where id=1;
commit;
SQL
psql "$dsn" -qAtc "select 'stored: run '||coalesce(max(check_run_id)::text,'none')||' in the old table, '||(select coalesce(max(check_run_id)::text,'none') from check_run_verdicts where check_name='merge-window')||' in the new; attempt unresolved: '||(select string_agg(unresolved::text,',') from merge_window_post_attempts) from merge_window_verdicts"
echo "== $v: two connections of a frozen process, then another installation's writes"
psql "$dsn" -qAtc "begin" -c "insert into merge_window_post_attempts(installation,attempted_at) values('installation:stopped',now())" -c '\! sleep 9' -c "commit" > "$d/w.$v" 2>&1 &
sleep 0.4
psql "$dsn" -qAtc "begin" -c "insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:stopped',now(),'merge-window')" -c '\! sleep 9' -c "commit" > "$d/b.$v" 2>&1 &
sleep 0.4
t() { local s=$(date +%s.%N); psql "$dsn" -qAt -v ON_ERROR_STOP=1 "${@:2}" 2>&1 | cut -c1-140; echo "$1: $(python3 -c "import time;print(round(time.time()-$s,2))") s"; }
t "reserve, this build (delete, insert)" -c begin -c "delete from check_run_post_attempts where installation=any('{installation:2,mirrored:installation:2}') and attempted_at<=now()-interval '1 hour' and not unresolved" -c "insert into check_run_post_attempts(installation,attempted_at,check_name) values('installation:2',now(),'merge-window')" -c commit
t "confirm, older build (insert, update)" -c begin -c "insert into merge_window_verdicts values ('o/z','h2',13,'failure','Held','',now(),true) on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id" -c "update merge_window_post_attempts set unresolved=false where id=1" -c commit
wait
echo "frozen window: $(tr '\n' ' ' < "$d/w.$v" | cut -c1-120)"; echo "frozen bot: $(tr '\n' ' ' < "$d/b.$v" | cut -c1-120)"
psql "$dsn" -qAtc "select 'attempts stored: '||string_agg(installation, ', ' order by id) from check_run_post_attempts" -c "select 'verdict of o/z in the new table: '||count(*) from check_run_verdicts where head_sha='h2'"
t "the next write, nobody frozen" -c "update check_run_post_attempts set unresolved=false where id=1"
psql "$base" -qAtc "drop database if exists $db with (force)"
