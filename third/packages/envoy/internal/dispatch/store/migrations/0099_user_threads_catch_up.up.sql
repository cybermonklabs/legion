-- replaces: 0099_user_threads_catch_up.up.sql sha256:58ced261637890e323a9c83a9141a601bee4b3187f3ac15079587ae9e988bc45
-- replaces: 0099_user_threads_catch_up.up.sql sha256:374a3862223e133cb69e1cd0ff51256862ec6c060b7ae074644a8e590f6efa71
-- replaces: 0099_user_threads_catch_up.up.sql sha256:beaa0b44740beefa7d62a59200f3b3bfe50858f4a40016ceabfb8fdc6a700579
-- replaces: 0099_user_threads_catch_up.up.sql sha256:c644dca5dc96a4e95d8e7f23f69ea70db65688916a9ad1ad0585b2c274eb0edd
with recursive message_walk as (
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
  select coalesce(c.ask_id, c.reply_to, c.id) as thread_id, c.id as write_id,
         c.author->>'kind' as author_kind, c.author->>'id' as author_id, c.created_at as at
  from comments c
  union all
  select a.id, a.id, 'user', a.answer->>'user', (a.answer->>'at')::timestamptz
  from asks a where a.answer->>'user' is not null
  union all
  select r.root, m.id, m.author->>'kind', m.author->>'id', m.created_at
  from message_roots r join messages m on m.id = r.id
),
keyed as (
  select thread_id, write_id, at,
         case when author_kind = 'user' then user_threads_login(author_id) else author_kind || ':' || author_id end as writer
  from writes
),
missed as (
  select distinct on (u.login, u.thread_id) u.login, u.thread_id, k.at, k.write_id
  from user_threads u
  join keyed k on k.thread_id = u.thread_id and k.writer <> u.login
  where k.at > coalesce(u.replied_at, '-infinity')
  order by u.login, u.thread_id, k.at desc, k.write_id desc
)
update user_threads u set
  replied_at = greatest(u.replied_at, m.at),
  last_reply_id = case when u.replied_at is null or m.at > u.replied_at then m.write_id else u.last_reply_id end
from missed m
where u.login = m.login and u.thread_id = m.thread_id;
