-- 20261223091207_comment_blocks_copy.up.sql
--
-- The copy of message_blocks to comment_blocks: each block of a message becomes the block of its
-- comment with the same id and every column of the pair, node_id as comment/<id>#<block>. A new
-- block, one whose text changed, and one restored takes as its changed_revision the revision the
-- copy of the block states gave the comment (20261223091206), which owes its text; a block whose
-- text stands keeps its own, as the comment side's own index keeps an unchanged block's. A block of
-- a moved post's comment that the message no longer holds is deleted.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a block that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on comment_blocks and each source row lock on
-- message_blocks. Half a second, shorter than deadlock_timeout, makes a lock cycle with a base
-- transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one reads a comment's blocks only for a
-- comment it indexed, which is no moved post's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into comment_blocks as c (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                 changed_revision, changed_at, removed_at)
select b.message_id, b.block_id, regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type, b.text_sha256,
       b.excerpt, b.created_at, b.made_at,
       case
         when cb.comment_id is null
              or (b.removed_at is null and (cb.removed_at is not null or cb.text_sha256 is distinct from b.text_sha256))
           then greatest(coalesce(s.revision, 1), 1)
         else cb.changed_revision
       end,
       b.changed_at, b.removed_at
from message_blocks b
left join comment_blocks cb on cb.comment_id = b.message_id and cb.block_id = b.block_id
left join comment_block_state s on s.comment_id = b.message_id
for share of b
on conflict (comment_id, block_id) do update set
  node_id = excluded.node_id, position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
  excerpt = excluded.excerpt, created_at = excluded.created_at, made_at = excluded.made_at,
  changed_revision = excluded.changed_revision, changed_at = excluded.changed_at, removed_at = excluded.removed_at
where (c.node_id, c.position, c.type, c.text_sha256, c.excerpt, c.created_at, c.made_at, c.changed_revision, c.changed_at,
       c.removed_at)
      is distinct from
      (excluded.node_id, excluded.position, excluded.type, excluded.text_sha256, excluded.excerpt, excluded.created_at,
       excluded.made_at, excluded.changed_revision, excluded.changed_at, excluded.removed_at);

delete from comment_blocks c
using messages m
where m.id = c.comment_id
  and not exists (select from message_blocks b where b.message_id = c.comment_id and b.block_id = c.block_id);
