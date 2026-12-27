package store

// movedRootlessComments is the statement of the copy's step that carries a message no root
// reaches, one in a cycle of in_reply_to, which no writer of the base makes: it has no head, so it
// is carried after the threads as its own head with no reply_to, and its answers is written once
// every such message stands. It stands in a file of its own, apart from the step list's write of
// comments, since each write into a thread has a site of its own (threadwrites.Sites).
const movedRootlessComments = movedThreadWalk + `,
		batch as (
		  select m.id from messages m
		  where not exists (select from thread t where t.id = m.id) and ($1::uuid is null or m.id > $1::uuid)
		  order by m.id limit $2
		),
		source as (select m.* from batch b join messages m on m.id = b.id for share of m),
		written as (
		  insert into comments as c (id, issue_key, author, body, created_at, direct_session_id, carried_role, broadcast_id,
		                             broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote,
		                             replies_to_occurrence, moved, send_key_form, attempt_import_target, attempt_import_through)
		  select m.id, m.issue_key, m.author, m.body, m.created_at, mirror_message_owner(m.id), mirror_message_carried_role(m.id),
		         m.broadcast_id, m.broadcast_position, regexp_replace(m.replies_to_block, '^message/', 'comment/'),
		         m.edited_at, m.deleted_at, m.deleted_by, m.replies_to_quote, m.replies_to_occurrence, true, 'message',
		         m.target,
		         coalesce((select max(d.attempt) from message_deliveries d where d.message_id = m.id), 0)
		  from source m
		  on conflict (id) do update set
		    issue_key = excluded.issue_key, author = excluded.author, body = excluded.body, created_at = excluded.created_at,
		    direct_session_id = case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
		    carried_role = excluded.carried_role,
		    broadcast_id = excluded.broadcast_id, broadcast_position = excluded.broadcast_position,
		    replies_to_block = excluded.replies_to_block, edited_at = excluded.edited_at, deleted_at = excluded.deleted_at,
		    deleted_by = excluded.deleted_by, replies_to_quote = excluded.replies_to_quote,
		    replies_to_occurrence = excluded.replies_to_occurrence, moved = true
		  where (c.issue_key, c.author, c.body, c.created_at, c.direct_session_id, c.carried_role, c.broadcast_id,
		         c.broadcast_position, c.replies_to_block, c.edited_at, c.deleted_at, c.deleted_by, c.replies_to_quote,
		         c.replies_to_occurrence, c.moved)
		        is distinct from
		        (excluded.issue_key, excluded.author, excluded.body, excluded.created_at,
		         case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
		         excluded.carried_role, excluded.broadcast_id, excluded.broadcast_position, excluded.replies_to_block,
		         excluded.edited_at, excluded.deleted_at, excluded.deleted_by, excluded.replies_to_quote,
		         excluded.replies_to_occurrence, true)
		)
		select count(*) over (), id::text from batch order by id desc limit 1`
