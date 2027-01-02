set client_min_messages = error;
\set ON_ERROR_STOP 1
delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read; delete from comments;
begin;
set local session_replication_role = replica;
insert into messages (id, author, body, target, created_at) values
 ('00000000-0000-0000-0000-0000000000b1','{"kind":"user","id":"alice"}','asks','session:s1', now() - interval '2 hours');
insert into messages (id, author, body, target, in_reply_to, created_at) values
 ('00000000-0000-0000-0000-0000000000b2','{"kind":"session","id":"s1"}','answers','session:s1','00000000-0000-0000-0000-0000000000b1', now() - interval '1 hour');
insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice','00000000-0000-0000-0000-0000000000b1', now());
commit;
select count(*) as comments_before from comments;
begin;
set local dispatch.mirroring = 'on';
select message_comments_make(array['00000000-0000-0000-0000-0000000000b1','00000000-0000-0000-0000-0000000000b2']::uuid[]);
commit;
select right(comment_id::text,2) old_row from user_agent_comment_thread_dismissed;
select right(thread_id::text,2) new_row, agent_session_id, read_through = (select created_at from comments where id=thread_id) as starts_at_first_post, dismissed_at is not null dismissed from user_threads;
