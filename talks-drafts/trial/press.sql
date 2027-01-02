\set ON_ERROR_STOP 1
\timing on
\o /dev/null
select count(*) from user_threads;
\o
\echo ---- the release before, on the schema without our triggers
begin;
drop trigger user_threads_of_conversation_dismissal on user_agent_comment_thread_dismissed;
delete from user_agent_reply_read where login='alice';
delete from user_agent_comment_thread_dismissed where login='alice';
create temp table picked on commit drop as select id, direct_session_id s, created_at from comments where direct_session_id is not null and reply_to is null and author->>'id'='alice' order by id limit :n;
\echo read
insert into user_agent_reply_read (login, session_id, reply_id) select 'alice', c.direct_session_id, c.id from comments c join picked on picked.id = c.reply_to where c.author->>'kind'='session' order by c.id on conflict do nothing;
\echo dismiss
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select 'alice', id, now() from picked order by id on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at;
rollback;
\echo ---- this release
begin;
delete from user_threads where login='alice' and agent_session_id is not null;
delete from user_agent_reply_read where login='alice';
create temp table picked on commit drop as select id, direct_session_id s, created_at from comments where direct_session_id is not null and reply_to is null and author->>'id'='alice' order by id limit :n;
\echo dismiss
insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at) select 'alice', id, 'comment', s, created_at, now() from picked order by id on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at;
\echo read
update user_threads h set read_through = (select max(created_at) from comments c where c.reply_to = h.thread_id and c.author->>'kind'='session') where login='alice' and agent_session_id is not null;
rollback;
