-- 20261122075823_comment_block_text_starts.up.sql
--
-- The transaction that wrote each text row of a comment's blocks:
--   comment_block_text_starts   one row for each comment_block_texts row inserted after this
--                               migration, under the text row's key (comment_id, block_id,
--                               revision), with transaction_started_at, the start of the
--                               transaction that inserted the text row, Postgres's now(), which
--                               the column's default gives it. The trigger below writes it: no
--                               writer names the table. A text row written before this migration
--                               has no row here.
--
-- The keyword fill takes the whole body of a comment whose comment.created event cut it from
-- revision 1 of the comment's blocks only where the comment's own transaction wrote revision 1
-- (textversions' firstRevisionBody): a comment is indexed in the transaction that writes it, so
-- revision 1 is then the body it was written with, while a revision 1 the block index's
-- reconciliation wrote later, for a comment an older build wrote, is not that write's. The event's
-- created_at is its transaction's start, and the fill compared it with the block row's created_at,
-- which held its inserting transaction's start while the row took the column's default. This
-- release writes a block row's created_at as the moment of the write it indexes (refs'
-- queueBlocks), so that the part_of graph_edges answers from the row on the release before this one
-- is the part_of the store dates at that moment. A comment's moment is its created_at, a clock read
-- taken after its transaction began, and the reconciliation writes the same moment for a comment no
-- one edited, so neither moment tells the comment's own transaction from a later one. This table
-- does: revision 1's text rows are inserted by the index that writes revision 1, and the trigger
-- records that insert's transaction start beside each. The index updates a text on its insert's
-- conflict arm (refs' queueBlocks), which fires no insert trigger, so the update keeps the row's
-- start, as an update of a block row keeps its created_at; a text row deleted takes its start with
-- it (on delete cascade). The function names the table by its schema, as the fill's reader does,
-- so no writer's search_path sends the row elsewhere.
--
-- A table of its own, and not a column of comment_block_texts: adding a column takes ACCESS
-- EXCLUSIVE on the table, which holds off every reader of it too, and comment_block_texts is one of
-- the tables that long reads hold, so no migration takes that lock on it.
--
-- The table is new and holds no row, and every existing text row has no start, which is true of it,
-- since no transaction start was recorded before; the fill reads the block row's created_at for such
-- a row, which the builds before this release left to the column's default. The foreign key and
-- `create trigger` each take SHARE ROW EXCLUSIVE on comment_block_texts for their catalogue write,
-- and hold it until the migration commits, at once, since no statement after them waits on
-- anything: the lock waits only for the writers of comment_block_texts, every index of a comment,
-- and for no reader, and holds off each writer queued behind it for that write alone. No statement
-- takes ACCESS EXCLUSIVE on comment_block_texts, and none takes a lock of another table but the new
-- one, so the migration closes no cycle with a comment write of the release still serving. Half a
-- second bounds the wait, as 20261122100122 bounds its own: past it the migration fails with 55P03
-- having applied nothing, the writes go on, and the runner applies it again
-- (pgmigrate.LockTimeoutAttempts). Each text row inserted later writes one row here beside it. The
-- release before this one never reads the table, and its inserts into comment_block_texts during a
-- roll fire the trigger too, so every text row written since this migration records its start,
-- whichever build wrote it; rolling back past this migration is an image rollback alone, after which
-- the trigger goes on recording the starts of the build rolled back to, which reads none of them.
set local lock_timeout = '500ms';

create table comment_block_text_starts (
  comment_id uuid not null,
  block_id text not null,
  revision integer not null,
  transaction_started_at timestamptz not null default now(),
  primary key (comment_id, block_id, revision),
  foreign key (comment_id, block_id, revision)
    references comment_block_texts (comment_id, block_id, revision) on delete cascade
);

create function comment_block_text_starts_record() returns trigger language plpgsql as $$
begin
  insert into public.comment_block_text_starts (comment_id, block_id, revision)
  values (new.comment_id, new.block_id, new.revision)
  on conflict (comment_id, block_id, revision) do nothing;
  return null;
end;
$$;

create trigger comment_block_text_starts_record after insert on comment_block_texts
  for each row execute function comment_block_text_starts_record();
