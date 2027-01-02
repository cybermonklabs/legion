-- 20270102110047_doc_room_state_move_archive.up.sql
--
-- The move archive of a document: what the server keeps so that a peer's late typing survives a
-- move of the block it typed in. A document has no archive until its first move.
--
--   move_checkpoint       the document with no garbage collection, encoded as one Yjs V1 update,
--                         through the doc_updates version move_checkpoint_head.
--   move_checkpoint_head  the doc_updates version that move_checkpoint includes. The archive is the
--                         checkpoint and, after it, each doc_updates row with a higher version, in
--                         version order.
--   move_generation       doc_room_state.generation when the archive was written. A replaced
--                         history (a prune or a rebuild raises the generation) leaves no archive.
--   move_deletes          artifact_deletions.delete_count when the archive was written. A delete
--                         of the document leaves no archive.
--   move_correspondence   the moves stored so far and the characters, text slots and elements
--                         they connect, as JSON.
--
-- The archive counts only while move_checkpoint_head is not null, move_generation equals
-- generation and move_deletes equals the document's current delete count.
--
-- Additive: the release before names its columns of doc_room_state and never reads these ones, and
-- nullable columns with no default are a catalog change that rewrites no row. A row with no archive
-- needs no backfill, and rollback is the down migration. The catalog change holds doc_room_state
-- ACCESS EXCLUSIVE for its catalog write, and its wait for that lock stops at 3 s, so the table's
-- reads and writes queue behind it no longer than that.
--
-- Rollback: 20270102110047_doc_room_state_move_archive.down.sql.

set local lock_timeout = '3s';
alter table public.doc_room_state
    add column move_checkpoint bytea,
    add column move_checkpoint_head bigint,
    add column move_generation bigint,
    add column move_deletes bigint,
    add column move_correspondence jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (move_checkpoint, move_checkpoint_head, move_generation, move_deletes, move_correspondence)
      on public.doc_room_state to dispatch_reader;
  end if;
end
$$;
