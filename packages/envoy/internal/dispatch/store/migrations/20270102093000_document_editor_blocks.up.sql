-- The large blocks of a document whose text the document editor's own code wrote: it reads such a
-- text, and writes the same bytes again. A change inside one of them is read with the words around it
-- alone, where the whole block would otherwise be read and written again (package blockcut).
--
--   artifact_id  the document's artifacts row, whose delete takes this row with it.
--   sums         for each such block, blockcut.Sum of its Markdown: a SHA-256 that holds the number of
--                the code that wrote it too, so a text of any other writer meets none of them.
--
-- The write of a version replaces the sums by those of its own blocks, where the editor's code wrote
-- one of them, and otherwise leaves the row. A sum that nothing meets any more does no harm. A row is
-- only ever a saving: a block whose sum is missing is read whole at its next change.
--
-- This migration fills nothing. Its foreign key takes SHARE ROW EXCLUSIVE on artifacts until the
-- transaction commits, which waits for the writers of artifacts in flight and for no read, bounded by
-- the runner's lock_timeout. The release before this one neither reads nor writes the table. Rolling
-- back past this migration is an image rollback alone.
create table document_editor_blocks (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    sums bytea[] not null
);

grant select (artifact_id, sums) on document_editor_blocks to dispatch_reader;
