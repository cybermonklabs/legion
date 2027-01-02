-- Replies that a dismissal covers and that still count as unread today. After the merge they count as read.
-- Reads only. Works before and after #22146: before it, no dismissal has the column uncovered, and none is left out.
select count(*) as replies, count(distinct (marked.login, marked.comment_id)) as conversations, count(distinct marked.login) as persons,
       count(*) filter (where reply.author->>'id' is distinct from root.direct_session_id) as of_a_second_agent,
       max(reply.created_at) as newest
from user_agent_comment_thread_dismissed marked
join comments root on root.id = marked.comment_id and root.direct_session_id is not null
join comments reply on reply.reply_to = root.id and reply.author->>'kind' = 'session'
left join user_agent_read seen on seen.login = marked.login and seen.session_id = root.direct_session_id
left join user_agent_state cleared on lower(cleared.login) = marked.login and cleared.session_id = root.direct_session_id
where reply.created_at > coalesce(greatest(seen.read_through, cleared.cleared_before), '-infinity')
  and not exists (select from user_agent_reply_read listed where listed.login = marked.login and listed.reply_id = reply.id)
  and not coalesce(to_jsonb(marked)->'uncovered', 'null') @> to_jsonb(reply.id::text);
