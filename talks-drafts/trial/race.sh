set -eu
DSN=$(echo "$LEGION_TEST_PG_DSN" | sed -E 's#(://[^/]*)/[^?]*#\1/talks_race#')
cd "$(dirname "$0")"; label=$1; extra=${2:-}; secs=${3:-8}
psql "$DSN" -X -q -v ON_ERROR_STOP=1 -f race-setup.sql
if [ -n "$extra" ]; then psql "$DSN" -X -q -v ON_ERROR_STOP=1 -c "$extra"; fi
args=(); for w in older_dismiss older_restore older_read newer_dismiss newer_restore newer_read agent_reply; do echo "select $w();" > w_$w.sql; args+=(-f w_$w.sql); done
pgbench --verbose-errors -n -c 12 -j 2 -T $secs --max-tries=1 --failures-detailed "${args[@]}" "$DSN" > out.txt 2> err.txt || true
grep -iE -A6 'deadlock' err.txt | grep -v '^ *$' | cut -c1-260 | sed -n 1,24p || true
psql "$DSN" -X -At -F' ' -c "
with last as (select distinct on (root) root, at from race_log order by root, n desc),
 list as (select login, reply_id from user_agent_reply_read),
 replies as (select c.id, c.created_at, r.login, r.id as root from comments c join race_roots r on r.id = c.reply_to where c.author ->> 'kind' = 'session'),
 read as (select p.id, p.login, exists (select from list l where l.login = p.login and l.reply_id = p.id) as in_list,
   exists (select from user_threads t where t.login = p.login and t.thread_id = p.root and t.read_through >= p.created_at) as by_time from replies p)
select '$label: ' || (select count(*) from race_log) || ' dismissal writes, ' || (select count(*) from replies) || ' replies; wrong in new ' ||
 (select count(*) from race_roots r left join last l on l.root = r.id left join user_threads t on t.thread_id = r.id and t.login = r.login where l.at is distinct from t.dismissed_at) || ', wrong in old ' ||
 (select count(*) from race_roots r left join last l on l.root = r.id left join user_agent_comment_thread_dismissed d on d.comment_id = r.id and d.login = r.login where l.at is distinct from d.dismissed_at) ||
 ', builds differ on read ' || (select count(*) from read where by_time and not in_list) ||
 ', read mark lost ' || (select count(*) from race_seen s join read using (login) where read.id = s.reply and not (in_list or by_time)) ||
 ', read but never seen ' || (select count(*) from read where (in_list or by_time) and not exists (select from race_seen s where s.reply = read.id))"
grep -m2 -E 'actually processed|deadlock failures' out.txt | tr '\n' ';'; echo
