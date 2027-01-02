set session_replication_role = replica;
insert into comments (id, direct_session_id, author, body, created_at)
 select md5(login||n)::uuid, 'agent-'||(n%agents), jsonb_build_object('kind','user','id',login), 'Q '||n, now()-interval '40 days'+n*interval '5 minutes'
 from (values ('long',2,2),('many',415,412),('big',3000,412),('quiet',300,60)) who(login,convs,agents) cross join lateral generate_series(0,convs-1) n;
insert into comments (direct_session_id, reply_to, author, body, created_at)
 select c.direct_session_id, c.id, jsonb_build_object('kind','session','id',c.direct_session_id), 'A '||k, c.created_at+k*interval '1 minute'
 from comments c cross join lateral generate_series(1, case c.author->>'id' when 'long' then 2000 when 'many' then 10 when 'big' then 4 else 2 end) k where c.direct_session_id like 'agent-%' and c.reply_to is null;
insert into comments (direct_session_id, author, body, created_at) select 'agent-'||(n%412), jsonb_build_object('kind','user','id','other-'||n%50), 'O', now()-n*interval '1 minute' from generate_series(1,20000) n;
insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
 select author->>'id', id, 'comment', direct_session_id, created_at, case when author->>'id'='big' or right(id::text,1)<'8' then now() end from comments
 where direct_session_id like 'agent-%' and reply_to is null and author->>'id' in ('long','many','big');
set session_replication_role = origin;
vacuum analyze comments; vacuum analyze user_threads; vacuum analyze user_agent_reply_read;
select author->>'id', count(*) from comments where reply_to is null and author->>'id' in ('long','many','big','quiet') group by 1;
