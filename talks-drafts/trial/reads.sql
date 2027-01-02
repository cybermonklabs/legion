-- The statements of the program, with literal SQL where a Go function gives a part. $1 is the canonical login.
-- <ReplyRead(row, agent, viewer)> is inboxsql.ReplyRead. Times of these reads on 10,000 conversations are in README.md.

-- 1. The person's conversation rows: once per statement, then joined by a hash. Never ask it in a subquery per root.
--    The index user_threads_conversations holds every column.
conversation_marks as materialized (
	select thread_id, read_through, dismissed_at from user_threads where login = $1 and agent_session_id is not null
)
-- roots of the states inbox and unread:
--   from comments c left join conversation_marks held on held.thread_id = c.id
--   where <MyAgentRootFilter("c")> and held.dismissed_at is null
--   and each root gives held.read_through as read_through, for the facts of the row
-- roots of the state dismissed, one page:
--   select thread_id as root_id, dismissed_at, read_through from user_threads
--   where login = $1 and agent_session_id is not null and dismissed_at is not null
--   order by dismissed_at desc, thread_id desc limit …

-- 2. A reply is unread:
reply.created_at > coalesce(greatest(<time of the agent>, <read_through of the conversation>), '-infinity'::timestamptz)
and not exists (select 1 from user_agent_reply_read listed where listed.login = $1 and listed.reply_id = reply.id)

-- 3. How far a person has read each root, once they were shown some replies. Run it after the locks, in a statement of its own.
with marks as materialized (…),                         -- MyAgentMarks
person as materialized (select <RecordedPersonSQL('$1::text')> as arg),
root as (
	select root.id, root.direct_session_id as session_id,
	       greatest(held.read_through, (select at from marks where marks.session_id = root.direct_session_id)) as read_through
	from comments root left join user_threads held on held.login = $1 and held.thread_id = root.id
	where root.id = any($2::uuid[]) and root.direct_session_id is not null and root.reply_to is null
	  and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1
), reply as (
	select root.id as root_id, root.session_id, reply.created_at,
	       reply.id <> all($3::uuid[])                  -- for the person's own reply: not <ReplyRead(reply, root.session_id, the request)>
	       and not exists (select 1 from user_agent_reply_read listed where listed.login = $1 and listed.reply_id = reply.id) as unseen,
	       reply.author->>'id' = root.session_id        -- a reply of a second agent holds nothing up, if the request may read it
	       or not <ReplyRead(reply, root.session_id, the request)> as holds
	from root join comments reply on reply.reply_to = root.id
	where reply.author->>'kind' = 'session' and reply.created_at > coalesce(root.read_through, '-infinity'::timestamptz)
	  and <ReplyRead(reply, root.session_id, (select arg from person))>
), walked as (                                          -- a reply at the same time as a missed one is after the gap too
	select root_id, session_id, created_at, unseen, bool_or(unseen and holds) over (partition by root_id order by created_at) as after_gap from reply
)
select root_id, session_id, max(created_at) as at from walked where not after_gap and not unseen group by root_id, session_id
-- Carry session_id through. With a second join to root the planner compared every root with every reply: 17 s in place of 1 s.

-- 4. marks.ReadConversationsSQL(<3>):
insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through)
select $1, reads.root_id, 'comment', reads.session_id, reads.at from (<3>) reads order by reads.root_id
on conflict (login, thread_id) do update set read_through = excluded.read_through where held.read_through < excluded.read_through
returning thread_id::text, agent_session_id

-- 5. marks.DismissConversations: $2 through, $3 roots. The second column says whether the conversation was not dismissed before.
with prior as materialized (
	select thread_id, dismissed_at from user_threads where login = $1 and thread_id = any($3::uuid[])
), written as (
	insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
	select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now())
	from comments root where root.id = any($3::uuid[]) and root.direct_session_id is not null order by root.id
	on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at
	  where held.dismissed_at is null or held.dismissed_at < excluded.dismissed_at
	returning thread_id
)
select written.thread_id::text, prior.dismissed_at is null from written left join prior using (thread_id)

-- 6. marks.RestoreConversations:
update user_threads set dismissed_at = null
where login = $1 and thread_id = any($2::uuid[]) and agent_session_id is not null and dismissed_at is not null
returning thread_id::text
