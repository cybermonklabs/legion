-- 0098_user_threads_seed.up.sql
-- replaces: 0098_user_threads_seed.up.sql sha256:140557180bd8e0591c9be84ff7e060d8d01dfb66e2490f2ea0e1f5e239201b5f
-- LEGION-687: fills user_threads from history, one row per person per thread they wrote in: a
-- comment of theirs, an ask they asked, an answer they gave, or a message of theirs on an issue.
-- Every row starts read: the cutoff is the migration's own time, so the deploy turns no reply
-- already stored into an unread one, as 0051 did for direct messages (Sami's decision on
-- dispatch://LEGION-687/spec). replied_at and last_reply_id still record the newest write anyone
-- else made (a comment, a message, or an answer, which names its ask), so a later one is compared
-- with it. What counts as a write, and whose, is the triggers' rule (0095, 0096), read here the
-- same way: user_threads_login keys a person, and a message's thread is the root its in_reply_to
-- walk reaches in at most 64 steps.
--
-- 0095-0097's triggers are live by now, so a write that lands while this runs on a thread whose
-- participant already has a row is caught by the trigger, and the upsert merges with it by taking
-- the later of each time, never undoing the trigger's write. A participant this statement is
-- still inserting has no row the trigger can see, so 0099 catches those writes up.
-- Reads comments, asks, messages, issues and artifacts (ACCESS SHARE) and writes only user_threads.
--
-- Migrations `0095_user_threads` through `0099_user_threads_catch_up` build `user_threads`, the
-- table behind the Inbox's Reply rows. Migrations `20261105093500` through `20261105093503` add
-- its dismissal mark and two indexes: `user_threads_inbox`, which the Inbox list reads, and
-- `user_threads_dismissed`. The Dismissed view reads `user_threads_dismissed_covering`
-- (`20261221120305`), which has the key and predicate of `user_threads_dismissed`. Each trigger
-- has its own migration. The trigger's `SHARE ROW EXCLUSIVE` lock makes writes to its table wait;
-- reads do not.
--
-- A seeded row's read mark includes the newest reply already stored by the cutoff. On a copy of the
-- 2026-10-12 production dump (11,497 comments, 3,882 asks, 14,289 messages) the seed wrote 3,819
-- rows for three logins, all of them read, in 0.93 s.
--
-- replaces: 0098_user_threads_seed.up.sql sha256:6625dff547987c8d524c11b9527675798c7977f46c89f5c39fef3eaeb7ae6ca1
-- replaces: 0098_user_threads_seed.up.sql sha256:aa9593e4193d5dfe27e08f6f1671cff2814a4457656da350da54c0a530f2261e
-- replaces: 0098_user_threads_seed.up.sql sha256:3c579b259499469aa3faf4da3d9fb86e79acd576881111fc048ca569f9fd3334
-- `0095`–`0097` create functions and triggers and refuse or rewrite
-- no row, and `0098` and `0099` write only the table `0095` creates.
insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
with recursive cutoff(since) as (
  select now()
),
-- Each issue message's walk up in_reply_to, one row per step, as user_threads_message takes it:
-- the step-k row holds the k-th ancestor, and the walk stops after 64 steps.
message_walk as (
  select id, id as ancestor, in_reply_to as parent, 0 as depth
  from messages where issue_key is not null
  union all
  select w.id, m.id, m.in_reply_to, w.depth + 1
  from message_walk w join messages m on m.id = w.parent
  where w.depth < 64
),
message_roots as (
  select distinct on (id) id, ancestor as root from message_walk order by id, depth desc
),
writes as (
  select coalesce(c.ask_id, c.reply_to, c.id) as thread_id,
         case when c.ask_id is not null then 'ask' else 'comment' end as kind,
         c.id as write_id, c.author->>'kind' as author_kind, c.author->>'id' as author_id,
         c.created_at as at, true as is_reply, c.issue_key, c.artifact_id
  from comments c
  union all
  select a.id, 'ask', null, 'user', a.author->>'id', a.created_at, false, a.issue_key, a.artifact_id
  from asks a where a.author->>'kind' = 'user'
  union all
  select a.id, 'ask', a.id, 'user', a.answer->>'user', (a.answer->>'at')::timestamptz, true, a.issue_key, a.artifact_id
  from asks a where a.answer->>'user' is not null
  union all
  select r.root, 'message', m.id, m.author->>'kind', m.author->>'id', m.created_at, true, m.issue_key, null
  from message_roots r join messages m on m.id = r.id
),
keyed as (
  select w.*,
         case when w.author_kind = 'user' then user_threads_login(w.author_id) else w.author_kind || ':' || w.author_id end as writer
  from writes w
),
mine as (
  select writer as login, thread_id, max(kind) as kind, max(at) as own_at,
         any_value(issue_key) as issue_key, any_value(artifact_id) as artifact_id
  from keyed where author_kind = 'user'
  group by writer, thread_id
),
newest_by_writer as (
  select distinct on (thread_id, writer) thread_id, writer, at, write_id
  from keyed where is_reply
  order by thread_id, writer, at desc, write_id desc
),
newest_other as (
  select distinct on (m.login, m.thread_id) m.login, m.thread_id, n.at, n.write_id
  from mine m join newest_by_writer n on n.thread_id = m.thread_id and n.writer <> m.login
  order by m.login, m.thread_id, n.at desc, n.write_id desc
)
select m.login, m.thread_id, m.kind, coalesce(i.project_key, ar.project_key), m.issue_key,
       case when m.issue_key is null then m.artifact_id end,
       case when o.at is not null and o.at <= c.since then greatest(m.own_at, o.at) else m.own_at end,
       o.at, o.write_id
from mine m
cross join cutoff c
left join issues i on i.key = m.issue_key
left join artifacts ar on m.issue_key is null and ar.id = m.artifact_id
left join newest_other o on o.login = m.login and o.thread_id = m.thread_id
where coalesce(i.project_key, ar.project_key) is not null
on conflict (login, thread_id) do update set
  read_through = greatest(user_threads.read_through, excluded.read_through),
  replied_at = greatest(user_threads.replied_at, excluded.replied_at),
  last_reply_id = case
    when user_threads.replied_at is null or excluded.replied_at > user_threads.replied_at then excluded.last_reply_id
    else user_threads.last_reply_id
  end;
