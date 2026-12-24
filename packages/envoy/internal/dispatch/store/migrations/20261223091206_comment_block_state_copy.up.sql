-- 20261223091206_comment_block_state_copy.up.sql
--
-- The copy of message_block_state to comment_block_state: each message's block state becomes its
-- comment's, owed_at, windows_owed_at and body_sha256 with it, so a moved post's comment owes an
-- index or windows exactly while its message does and a tick after the migrations indexes and
-- re-windows no moved post its message does not owe. The columns the comment side alone has take
-- what the comment side's own index gives: revision is 1 at the copy for a post the base indexed
-- (body_sha256 set, or a block held), 0 for one it never indexed; a state an earlier trigger carried
-- and a later index missed, whose body_sha256 or blocks differ from the message's, takes the next
-- revision; next_block is one past the highest block number either side holds, removed blocks
-- included, so a later comment index takes no carried id. The copy of the blocks (20261223091207)
-- gives each block it writes that revision.
--
-- A revision the copy makes of a post that is indexed and not deleted queues its row of
-- comment_block_texts_owed (20261223091100): the sum of the body at the copy, and the blocks that
-- revision writes or removes, each block_id with its text_sha256, null for a removed one; at
-- revision 1 that is every block the message holds. Release 1's texts arm records each listed
-- block's text from that body, since SQL cannot split a body as itemblocks.Split does. A revision
-- already queued stands.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a state that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statement takes ROW EXCLUSIVE on comment_block_state and comment_block_texts_owed and
-- each source row lock on message_block_state, which a base index or settle of that message waits
-- on until this migration commits. Half a second, shorter than deadlock_timeout, makes a lock cycle
-- with a base transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one indexes no comment that owes nothing.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

with source as (
  select s.message_id, s.body_sha256, s.owed_at, s.windows_owed_at
  from message_block_state s
  for share of s
),
changed as (
  select b.message_id, b.block_id, case when b.removed_at is null then b.text_sha256 end as text_sha256
  from source s
  join message_blocks b on b.message_id = s.message_id
  left join comment_blocks cb on cb.comment_id = b.message_id and cb.block_id = b.block_id
  where cb.comment_id is null
     or (b.removed_at is null and (cb.removed_at is not null or cb.text_sha256 is distinct from b.text_sha256))
     or (b.removed_at is not null and cb.removed_at is null)
),
-- One aggregate per post, joined by its id: a subquery per post would read all of changed for
-- each post, a time that grows with the square of the posts.
listed as (
  select k.message_id,
         jsonb_agg(jsonb_build_object('block_id', k.block_id, 'text_sha256', k.text_sha256) order by k.block_id) as blocks
  from changed k
  group by k.message_id
),
planned as (
  select s.message_id, s.body_sha256, s.owed_at, s.windows_owed_at, cs.revision as stood_revision, l.blocks,
         case
           when cs.comment_id is null then
             case when s.body_sha256 is not null or exists (select from message_blocks b where b.message_id = s.message_id)
                  then 1 else 0 end
           when (s.body_sha256 is not null and cs.body_sha256 is distinct from s.body_sha256)
                or l.message_id is not null then cs.revision + 1
           else greatest(cs.revision, case when s.body_sha256 is not null then 1 else 0 end)
         end as revision,
         greatest(coalesce(cs.next_block, 1),
                  1 + coalesce((select max(substring(b.block_id from '^b([0-9]+)$')::integer)
                                from message_blocks b where b.message_id = s.message_id), 0),
                  1 + coalesce((select max(substring(b.block_id from '^b([0-9]+)$')::integer)
                                from comment_blocks b where b.comment_id = s.message_id), 0)) as next_block
  from source s
  left join comment_block_state cs on cs.comment_id = s.message_id
  left join listed l on l.message_id = s.message_id
),
written as (
  insert into comment_block_state as c (comment_id, revision, next_block, body_sha256, owed_at, windows_owed_at)
  select p.message_id, p.revision, p.next_block, p.body_sha256, p.owed_at, p.windows_owed_at from planned p
  on conflict (comment_id) do update set
    revision = excluded.revision, next_block = excluded.next_block, body_sha256 = excluded.body_sha256,
    owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at
  where (c.revision, c.next_block, c.body_sha256, c.owed_at, c.windows_owed_at)
        is distinct from
        (excluded.revision, excluded.next_block, excluded.body_sha256, excluded.owed_at, excluded.windows_owed_at)
  returning c.comment_id
)
insert into comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
select p.message_id, p.revision, encode(sha256(convert_to(m.body, 'UTF8')), 'hex'), coalesce(p.blocks, '[]'::jsonb)
from written w
join planned p on p.message_id = w.comment_id
join messages m on m.id = p.message_id
where p.revision > coalesce(p.stood_revision, 0) and p.body_sha256 is not null and m.deleted_at is null
on conflict (comment_id, revision) do nothing;
