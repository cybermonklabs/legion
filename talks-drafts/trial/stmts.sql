\set ON_ERROR_STOP 1
set client_min_messages = error;
delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read;
prepare dismiss(text, text, uuid[]) as with prior as materialized (
	select thread_id, dismissed_at from user_threads where login = $1 and thread_id = any($3::uuid[])
), written as (
	insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
	select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now())
	from comments root where root.id = any($3::uuid[]) and root.direct_session_id is not null order by root.id
	on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at
	  where held.dismissed_at is null or held.dismissed_at < excluded.dismissed_at
	returning thread_id
)
select right(written.thread_id::text,2), prior.dismissed_at is null as newly from written left join prior using (thread_id) order by 1;
select array_agg(id) as roots from comments where direct_session_id is not null and reply_to is null \gset
\echo first dismissal
execute dismiss('alice', (now() - interval '1 minute')::text, :'roots');
\echo the same time again
execute dismiss('alice', (now() - interval '1 hour')::text, :'roots');
\echo a later one
execute dismiss('alice', now()::text, :'roots');
update user_threads set dismissed_at = null where right(thread_id::text,2) = '01';
\echo after a restore of 01
execute dismiss('alice', now()::text, :'roots');
select count(*) filter (where d.dismissed_at is distinct from t.dismissed_at) as apart, count(*) from user_threads t full join user_agent_comment_thread_dismissed d on d.comment_id = t.thread_id and d.login = t.login;
