-- 20261223091200_comments_copy.up.sql
--
-- The copy of messages to comments, the first copy of this release: every message becomes the
-- comment of the same id, by storetest.MovedPairs' rules, as the mirror of messages
-- (20261223091103) carries one. The comment takes answers as the message's parent and reply_to as
-- the head of its thread: its root, or for a message more than 64 replies deep the message 64 steps
-- up, where the mirror's walk (mirror_thread_head) and the base's thread record stop, so the
-- carried reply's thread record names the thread the base's does. Its owner comes from the head
-- through the functions the mirror uses (20261223091100): on a thread with no issue, a head to
-- session:<id> gives direct_session_id; a head to role:<name> gives carried_role and, once an
-- attempt of the head reached a session, that session as direct_session_id; a head whose target
-- names neither, which no writer of the base makes and no reader of the base delivers, gives no
-- owner and its raw target as carried_role, which comments_one_owner_or_session admits. A message
-- on an issue has no owner session. A reply to a block names it as the parent's comment holds it,
-- comment/<id>#<block>. comments.moved is set on every carried row, also on a comment the mirror
-- inserted first, and a comment with no issue whose owner the mirror already moved keeps it.
-- Every mirror migration and the arm (20261223091136) come before this one, so a base write that
-- commits after this copy reached its row reaches the comment through the mirror.
--
-- The copy goes by depth in each thread, one statement for each depth, roots first: reply_to and
-- answers are foreign keys that cannot be deferred, and a message's created_at is its writer's
-- transaction start, which can precede its parent's, so no order of time keeps a reply after its
-- parent. A message no root reaches, one in a cycle of in_reply_to, which no writer of the base
-- makes, has no head: it is carried after the threads as its own head with no reply_to, and its
-- answers is written once every such message stands. Each statement reads its source rows `for
-- share`, so a base edit, delete or settle that commits while the statement runs either committed
-- before the statement locked its row, which the lock then reads as it stands, or waits for this
-- migration to commit and then reaches the comment through the mirror; no older value the
-- statement's snapshot holds is written over it. A comment that stands is written only where a
-- mapped column differs (`is distinct from`), so a row an earlier trigger carried and a later
-- write missed is made equal, and an equal one is not written. For a message deleted before the
-- copy, the comment's recorded block texts are cleared and its queued revisions deleted, as
-- refs.TombstoneItem does.
--
-- The copy runs under the mirroring guard (dispatch.mirroring, transaction-local), so it fires no
-- mirror and rewrites no message-side row, and the comments' owed-record triggers owe nothing for a
-- carried comment: a base tick between this copy and the copy of the block states
-- (20261223091206) indexes and re-windows no moved post. The other triggers of comments write as
-- for any comment: the search vector and queues, the thread records (with no reply mark under the
-- guard) and the watermarks. The copy writes no graph node and appends no event; the graph census's
-- comment pass states each carried comment's node.
--
-- The inserts take ROW EXCLUSIVE on comments and each row lock of `for share` on messages, which a
-- base write of that message waits on until this migration commits. Half a second, shorter than
-- deadlock_timeout, makes a lock cycle with a base transaction end as a lock timeout (55P03), not a
-- deadlock; the runner rolls this migration back and tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one reads a comment of an issue as it reads
-- any comment; rolling back past this migration leaves the copied comments in place.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

do $$
declare
  v_deepest integer;
  v_depth integer;
begin
  with recursive thread (id, depth) as (
    select m.id, 0 from messages m where m.in_reply_to is null
    union all
    select r.id, t.depth + 1 from messages r join thread t on r.in_reply_to = t.id
  )
  select max(depth) into v_deepest from thread;

  for v_depth in 0 .. coalesce(v_deepest, -1) loop
    with recursive thread (id, head, depth) as (
      select m.id, m.id, 0 from messages m where m.in_reply_to is null
      union all
      select r.id, case when t.depth < 64 then t.head else mirror_thread_head(r.id) end, t.depth + 1
      from messages r join thread t on r.in_reply_to = t.id
    )
    insert into comments as c (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role,
                               broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
                               replies_to_quote, replies_to_occurrence, moved)
    select m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, nullif(t.head, m.id),
           mirror_message_owner(t.head), mirror_message_carried_role(t.head),
           m.broadcast_id, m.broadcast_position, regexp_replace(m.replies_to_block, '^message/', 'comment/'),
           m.edited_at, m.deleted_at, m.deleted_by,
           m.replies_to_quote, m.replies_to_occurrence, true
    from thread t join messages m on m.id = t.id
    where t.depth = v_depth
    order by m.created_at, m.id
    for share of m
    on conflict (id) do update set
      issue_key = excluded.issue_key, author = excluded.author, body = excluded.body, created_at = excluded.created_at,
      answers = excluded.answers, reply_to = excluded.reply_to,
      direct_session_id = case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
      carried_role = excluded.carried_role,
      broadcast_id = excluded.broadcast_id, broadcast_position = excluded.broadcast_position,
      replies_to_block = excluded.replies_to_block, edited_at = excluded.edited_at, deleted_at = excluded.deleted_at,
      deleted_by = excluded.deleted_by, replies_to_quote = excluded.replies_to_quote,
      replies_to_occurrence = excluded.replies_to_occurrence, moved = true
    where (c.issue_key, c.author, c.body, c.created_at, c.answers, c.reply_to, c.direct_session_id, c.carried_role,
           c.broadcast_id, c.broadcast_position, c.replies_to_block, c.edited_at, c.deleted_at, c.deleted_by,
           c.replies_to_quote, c.replies_to_occurrence, c.moved)
          is distinct from
          (excluded.issue_key, excluded.author, excluded.body, excluded.created_at, excluded.answers, excluded.reply_to,
           case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
           excluded.carried_role, excluded.broadcast_id,
           excluded.broadcast_position, excluded.replies_to_block, excluded.edited_at, excluded.deleted_at,
           excluded.deleted_by, excluded.replies_to_quote, excluded.replies_to_occurrence, true);
  end loop;

  with recursive thread (id) as (
    select m.id from messages m where m.in_reply_to is null
    union all
    select r.id from messages r join thread t on r.in_reply_to = t.id
  )
  insert into comments as c (id, issue_key, author, body, created_at, direct_session_id, carried_role, broadcast_id,
                             broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote,
                             replies_to_occurrence, moved)
  select m.id, m.issue_key, m.author, m.body, m.created_at, mirror_message_owner(m.id), mirror_message_carried_role(m.id),
         m.broadcast_id, m.broadcast_position, regexp_replace(m.replies_to_block, '^message/', 'comment/'),
         m.edited_at, m.deleted_at, m.deleted_by,
         m.replies_to_quote, m.replies_to_occurrence, true
  from messages m
  where not exists (select from thread t where t.id = m.id)
  for share of m
  on conflict (id) do update set
    issue_key = excluded.issue_key, author = excluded.author, body = excluded.body, created_at = excluded.created_at,
    direct_session_id = case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
    carried_role = excluded.carried_role,
    broadcast_id = excluded.broadcast_id, broadcast_position = excluded.broadcast_position,
    replies_to_block = excluded.replies_to_block, edited_at = excluded.edited_at, deleted_at = excluded.deleted_at,
    deleted_by = excluded.deleted_by, replies_to_quote = excluded.replies_to_quote,
    replies_to_occurrence = excluded.replies_to_occurrence, moved = true;

  with recursive thread (id) as (
    select m.id from messages m where m.in_reply_to is null
    union all
    select r.id from messages r join thread t on r.in_reply_to = t.id
  )
  update comments c set answers = m.in_reply_to, reply_to = null
  from messages m
  where c.id = m.id and not exists (select from thread t where t.id = m.id)
    and (c.answers, c.reply_to) is distinct from (m.in_reply_to, null::uuid);
end $$;

update comment_block_texts t set text = null
from messages m
where m.deleted_at is not null and t.comment_id = m.id and t.text is not null;

delete from comment_block_texts_owed o
using messages m
where m.deleted_at is not null and o.comment_id = m.id;
