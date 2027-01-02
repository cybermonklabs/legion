\set ON_ERROR_STOP 1
set client_min_messages = error;
insert into projects (key, name, default_assignee, visibility) values ('OPENP','open','alice','public'),('PRIV','private','alice','private') on conflict do nothing;
insert into issues (key, project_key, number, title, created_by, rank) values ('PRIV-1','PRIV',1,'secret','{"kind":"user","id":"alice"}','a') on conflict do nothing;
set dispatch.viewer_open='false'; set dispatch.viewer_person='alice'; set dispatch.viewer_sees='OPENP,PRIV';
insert into agent_sessions (id, project_key, placed_by_broker, person) values ('s1','OPENP',true,null),('s2','PRIV',true,null),('s3',null,false,'alice') on conflict do nothing;
insert into key_fills (table_name, started_at, done_at) values ('comments',now(),now()),('user_threads',now(),now()),('user_agent_comment_thread_dismissed',now(),now()) on conflict do nothing; update key_fills set started_at=coalesce(started_at,now()), done_at=now(); delete from comments; delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read;
insert into comments (id, issue_key, author, body) values ('00000000-0000-0000-0000-0000000000a1','PRIV-1','{"kind":"user","id":"alice"}','on the issue') on conflict do nothing;
insert into comments (id, author, body, direct_session_id) values ('00000000-0000-0000-0000-000000000001','{"kind":"user","id":"alice"}','plain','s1') on conflict do nothing;
insert into comments (id, author, body, direct_session_id, replies_to_block) values ('00000000-0000-0000-0000-000000000002','{"kind":"user","id":"alice"}','quotes a secret','s1','dispatch://PRIV-1/comment/00000000-0000-0000-0000-0000000000a1') on conflict do nothing;
insert into comments (id, author, body, direct_session_id, answers, replies_to_quote) values ('00000000-0000-0000-0000-000000000003','{"kind":"user","id":"alice"}','answers a secret','s1','00000000-0000-0000-0000-0000000000a1','on the issue') on conflict do nothing;
insert into comments (id, author, body, direct_session_id) values ('00000000-0000-0000-0000-000000000004','{"kind":"user","id":"alice"}','to a private agent','s2'),('00000000-0000-0000-0000-000000000005','{"kind":"user","id":"alice"}','to my own agent','s3');
insert into comments (id, author, body, direct_session_id, reply_to) select gen_random_uuid(), jsonb_build_object('kind','session','id',direct_session_id),'an answer',direct_session_id,id from comments where direct_session_id is not null and reply_to is null;
insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) select id, 'alice', now() from comments where direct_session_id is not null and reply_to is null on conflict do nothing;
select right(c.id::text,2) id, c.project_key, c.owner, c.parties, c.target_project_keys, c.target_owner_required, c.target_parties from comments c where c.direct_session_id is not null and reply_to is null;
select right(comment_id::text,2) id, project_key, owner, parties, target_project_keys, target_owner_required, target_parties from user_agent_comment_thread_dismissed order by 1;
select right(thread_id::text,2) id, project_key, subject_project, owner, parties, target_project_keys, target_owner_required, target_parties, agent_session_id, dismissed_at is not null d, unread from user_threads where agent_session_id is not null order by 1;
select login, session_id, project_key, owner from user_agent_reply_read;
