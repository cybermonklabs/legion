-- 20261223091218_refs_copy.up.sql
--
-- The copy of each moved post's own references within refs: each from_kind 'message' row of a
-- message on an issue gives the from_kind 'comment' row of the same post and target, with its kind,
-- created_at, source_seq and excerpt. The base writes references of a message on an issue alone,
-- and reads a message with no issue as a gone source and deletes its references, so the pair holds
-- the posts on an issue alone, and a post with no issue keeps the references release 1 writes. A
-- comment row of a moved post on an issue whose message row is gone is deleted. The owed-record
-- trigger of refs returns under the guard, so the copy owes no forms pass.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a reference that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on refs and each source row lock. Half a second, shorter
-- than deadlock_timeout, makes a lock cycle with a base transaction end as a lock timeout (55P03),
-- which the runner retries within its budget (internal/pgmigrate/doc.go). The release before this
-- one reads a moved post's comment references as any comment's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into refs as c (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text,
                       excerpt_version)
select 'comment', r.from_id, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text,
       r.excerpt_version
from refs r
join comments m on m.id::text = r.from_id and m.moved and m.issue_key is not null
where r.from_kind = 'message'
for share of r
on conflict (from_kind, from_id, to_kind, to_id) do update set
  kind = excluded.kind, created_at = excluded.created_at, source_seq = excluded.source_seq,
  excerpt_block_id = excluded.excerpt_block_id, excerpt_text = excluded.excerpt_text, excerpt_version = excluded.excerpt_version
where (c.kind, c.created_at, c.source_seq, c.excerpt_block_id, c.excerpt_text, c.excerpt_version)
      is distinct from
      (excluded.kind, excluded.created_at, excluded.source_seq, excluded.excerpt_block_id, excluded.excerpt_text,
       excluded.excerpt_version);

delete from refs c
using messages m
where c.from_kind = 'comment' and c.from_id = m.id::text and m.issue_key is not null
  and not exists (select from refs r
                  where r.from_kind = 'message' and r.from_id = c.from_id and r.to_kind = c.to_kind and r.to_id = c.to_id);
