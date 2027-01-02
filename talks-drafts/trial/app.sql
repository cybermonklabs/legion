set client_min_messages = error;
\set ON_ERROR_STOP 0
delete from user_agent_comment_thread_dismissed; delete from user_threads;
grant select, insert, update, delete on user_threads, user_agent_comment_thread_dismissed, comments, user_agent_reply_read to dispatch_app;
set role dispatch_app;
\echo alice, who sees OPENP alone, dismisses each conversation
set dispatch.viewer_open='false'; set dispatch.viewer_person='alice'; set dispatch.viewer_sees='OPENP';
\set up 'on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at, read_through = greatest(user_threads.read_through, excluded.read_through) returning right(thread_id::text,2)'
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000001','comment','s1',now(),now()) :up;
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000003','comment','s1',now(),now()) :up;
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000003',now());
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000004','comment','s2',now(),now()) :up;
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000004',now());
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000005','comment','s3',now(),now()) :up;
select right(thread_id::text,2), dismissed_at is not null from user_threads order by 1;
select right(comment_id::text,2) from user_agent_comment_thread_dismissed order by 1;
select right(reply_id::text,2), session_id, owner from user_agent_reply_read;
\echo mallory, who sees OPENP, looks at alices rows
set dispatch.viewer_person='mallory';
select right(thread_id::text,2) from user_threads order by 1;
select right(comment_id::text,2) from user_agent_comment_thread_dismissed order by 1;
\echo alice restores, with both projects
set dispatch.viewer_person='alice'; set dispatch.viewer_sees='OPENP,PRIV';
update user_threads set dismissed_at = null where login='alice' and agent_session_id is not null returning right(thread_id::text,2);
select count(*) from user_agent_comment_thread_dismissed;
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('alice','00000000-0000-0000-0000-000000000004','comment','s2',now(),now()) :up;
reset role;
