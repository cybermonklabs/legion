\timing on
begin;
-- the release before: one insert into the list
explain (analyze, costs off) insert into user_agent_reply_read (login, session_id, reply_id)
select 'alice', c.direct_session_id, c.id from comments c join comments r on r.id = c.reply_to where r.author->>'id'='alice' and r.direct_session_id is not null and c.author->>'kind'='session' order by c.id on conflict do nothing;
rollback;
begin;
delete from user_threads where agent_session_id is not null and login='alice' and dismissed_at is null;
create temp table roots on commit drop as select array_agg(c.id) ids from comments c where c.direct_session_id is not null and c.reply_to is null and c.author->>'kind'='user' and lower(c.author->>'id')='alice';
explain (analyze, costs off) insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through)
  select 'alice', reads.root_id, 'comment', reads.session_id, reads.at from (
  with root as (
    select root.id, root.direct_session_id as session_id, held.read_through
    from comments root left join user_threads held on held.login = 'alice' and held.thread_id = root.id
    where root.id = any((select ids from roots)::uuid[]) and root.direct_session_id is not null and root.reply_to is null and root.author->>'kind' = 'user' and lower(root.author->>'id') = 'alice'
  ), reply as (
    select root.id as root_id, root.session_id, reply.created_at, reply.id is null and not exists (select from user_agent_reply_read l where l.login = 'alice' and l.reply_id = reply.id) as missed
    from root join comments reply on reply.reply_to = root.id
    where reply.author->>'kind' = 'session' and reply.created_at > coalesce(root.read_through, '-infinity')
  ), walked as (select root_id, session_id, created_at, bool_or(missed) over (partition by root_id order by created_at) as after_gap from reply)
  select root_id, session_id, max(created_at) as at from walked where not after_gap group by 1, 2) reads order by reads.root_id
  on conflict (login, thread_id) do update set read_through = excluded.read_through where held.read_through < excluded.read_through;
select count(*) from user_threads where agent_session_id is not null and login='alice';
-- a dismissal of every conversation in one press
explain (analyze, costs off) update user_threads set dismissed_at = now() where login='alice' and agent_session_id is not null;
rollback;
