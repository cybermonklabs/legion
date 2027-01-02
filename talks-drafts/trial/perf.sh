set -eu
B=$LEGION_TEST_PG_DSN; P=$(echo "$B" | sed -E 's#(://[^/]*)/[^?]*#\1/talks_perf#')
psql "$B" -Xq -c 'drop database if exists talks_perf' -c 'create database talks_perf template talks_new'
psql "$P" -Xq -v ON_ERROR_STOP=1 <<'SQL'
set client_min_messages = error;
set session_replication_role = replica;
delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read; delete from comments;
create temp table root as select gen_random_uuid() as id, i, 's'||(i % 50) as s, now() - interval '30 days' + i * interval '1 minute' as at from generate_series(1,10000) i;
insert into comments (id, author, body, direct_session_id, created_at) select id, '{"kind":"user","id":"alice"}', 'asks '||i, s, at from root;
insert into comments (author, body, direct_session_id, reply_to, created_at) select jsonb_build_object('kind','session','id',s), 'answers '||k, s, id, at + k * interval '10 seconds' from root, generate_series(1,3) k;
-- other people
create temp table other as select gen_random_uuid() as id, 's'||(i % 50) as s, 'p'||(i % 200) as p, now() - interval '20 days' + i * interval '1 minute' as at from generate_series(1,20000) i;
insert into comments (id, author, body, direct_session_id, created_at) select id, jsonb_build_object('kind','user','id',p), 'asks', s, at from other;
insert into comments (author, body, direct_session_id, reply_to, created_at) select jsonb_build_object('kind','session','id',s), 'answers', s, id, at + interval '10 seconds' from other;
-- 9,000 of 10,000 read; 8,000 of them dismissed
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select 'alice', id, at + interval '1 hour' from root where i <= 8000;
insert into user_agent_reply_read (login, session_id, reply_id) select 'alice', c.direct_session_id, c.id from comments c join root on root.id = c.reply_to where root.i <= 9000;
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) select 'alice', id, 'comment', s, at + interval '1 minute', case when i <= 8000 then at + interval '1 hour' end from root where i <= 9000;
insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, dismissed_at) select 'alice', gen_random_uuid(), 'comment', 'OPENP', null, now(), now(), case when i % 2 = 0 then now() end from generate_series(1,10000) i;
insert into user_agent_read (login, session_id, read_through) select 'alice', 's'||i, now() - interval '40 days' from generate_series(0,49) i;
SQL
psql "$P" -Xq -c 'vacuum analyze comments' -c 'vacuum analyze user_threads' -c 'vacuum analyze user_agent_reply_read' -c 'vacuum analyze user_agent_comment_thread_dismissed' -c 'vacuum analyze user_agent_read'
