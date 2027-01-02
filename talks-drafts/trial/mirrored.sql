-- A late reply that the message bridge makes: its comment is stored with dispatch.mirroring on, and its time is earlier
-- than the one up to which the person read. The time moves back, and a dismissal of the comment side stays for the bridge to end.
\set ON_ERROR_STOP 1
set client_min_messages = error;
delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read; delete from comments;
insert into comments (id, author, body, direct_session_id, created_at) values
 ('00000000-0000-0000-0000-0000000000c1','{"kind":"user","id":"alice"}','asks','s1', now() - interval '3 hours');
insert into comments (id, author, body, direct_session_id, reply_to, created_at) values
 ('00000000-0000-0000-0000-0000000000c3','{"kind":"session","id":"s1"}','second','s1','00000000-0000-0000-0000-0000000000c1', now() - interval '1 hour');
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
 select 'alice', '00000000-0000-0000-0000-0000000000c1', 'comment', 's1', created_at, now() from comments where id = '00000000-0000-0000-0000-0000000000c3';
begin;
set local dispatch.mirroring = 'on';
insert into comments (id, author, body, direct_session_id, reply_to, created_at) values
 ('00000000-0000-0000-0000-0000000000c2','{"kind":"session","id":"s1"}','first, stored late','s1','00000000-0000-0000-0000-0000000000c1', now() - interval '2 hours');
commit;
select c.body, t.read_through >= c.created_at as by_time, l.reply_id is not null as by_list, t.dismissed_at is not null as dismissed,
 exists (select from user_agent_comment_thread_dismissed) as old_row
from comments c left join user_threads t on t.thread_id = c.reply_to left join user_agent_reply_read l on l.reply_id = c.id
where c.reply_to is not null order by c.created_at;
