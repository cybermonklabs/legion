-- 20261223091208_comment_block_refs_copy.up.sql
--
-- The copy of message_block_refs to comment_block_refs: each block reference of a message on an
-- issue becomes its comment's, from_node as comment/<id>#<block>, with created_at and source_seq.
-- The base writes block references of a message on an issue alone, and reads a message with no
-- issue as a gone source and deletes its references, so the pair holds the posts on an issue alone,
-- and a post with no issue keeps the references release 1 writes. A block reference of a moved
-- post's comment on an issue that the message no longer holds is deleted. The owed-record triggers
-- of comment_block_refs return under the guard, so the copy owes no forms pass.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a reference that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on comment_block_refs and each source row lock on
-- message_block_refs. Half a second, shorter than deadlock_timeout, makes a lock cycle with a base
-- transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one reads a comment's block references only
-- for a comment it indexed, which is no moved post's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into comment_block_refs as c (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
select r.message_id, r.block_id, regexp_replace(r.from_node, '^message/', 'comment/'), r.to_kind, r.to_id, r.kind,
       r.created_at, r.source_seq
from message_block_refs r
join messages m on m.id = r.message_id and m.issue_key is not null
for share of r
on conflict (comment_id, block_id, to_kind, to_id, kind) do update set
  from_node = excluded.from_node, created_at = excluded.created_at, source_seq = excluded.source_seq
where (c.from_node, c.created_at, c.source_seq) is distinct from (excluded.from_node, excluded.created_at, excluded.source_seq);

delete from comment_block_refs c
using messages m
where m.id = c.comment_id and m.issue_key is not null
  and not exists (select from message_block_refs r
                  where r.message_id = c.comment_id and r.block_id = c.block_id and r.to_kind = c.to_kind
                    and r.to_id = c.to_id and r.kind = c.kind);
