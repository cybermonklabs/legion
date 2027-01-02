-- The reading of each document's newest text that was read back: the text, parsed again, is the
-- document, and makes so many elements, nodes and table cells (pmdoc.ReadingRecord). The next edit
-- of a document that no room of its server holds starts from it and reads only the blocks it
-- changes, where it would otherwise read the whole text again while it holds the document's lock.
--
--   artifact_id         the document's artifacts row, whose delete takes this row with it.
--   doc_update_version, history_generation
--                       the last of the document's doc_updates that the reading covers, in the
--                       generation of its history (doc_room_state.generation) that the update is of.
--                       The reading is of the document at that update and of no later one, because
--                       two documents can have one text that only one of them reads back as: a bare
--                       address reads back as a link, whether or not the document links it. A write
--                       of the server that leaves the text as it is moves the row along: one that
--                       sets or takes a comment's mark, or that only records a comment's change
--                       beside the text.
--   text_sha256         the SHA-256 of the text, which a build that writes the document otherwise
--                       does not meet.
--   schema_digest       the block schema the text was read under (pmdoc.Schema.Digest).
--   renderer_version    pmdoc.RendererVersion of the build that wrote and read it.
--   elements, nodes, cells
--                       what the text makes.
--
-- The write of an edit's or an upload's version replaces the row where it knows the reading of its
-- text, and otherwise leaves it. A row is only ever a saving: a reader that finds none, or one that
-- is not of the document, the text, the schema and the renderer it has, reads the whole text.
--
-- This migration fills nothing. Its foreign key takes SHARE ROW EXCLUSIVE on artifacts until the
-- transaction commits, which waits for the writers of artifacts in flight and for no read, bounded
-- by the runner's lock_timeout. The release before this one neither reads nor writes the table: a
-- version it writes beside this one adds an update, so the row is no longer of the document. Rolling
-- back past this migration is an image rollback alone.
create table document_version_totals (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    doc_update_version bigint not null,
    history_generation bigint not null,
    text_sha256 bytea not null,
    schema_digest text not null,
    -- pmdoc.RendererVersion is a small count, as artifact_versions.renderer_version is.
    -- squawk-ignore prefer-bigint-over-int
    renderer_version integer not null,
    elements bigint not null,
    nodes bigint not null,
    cells bigint not null
);

grant select (artifact_id, doc_update_version, history_generation, text_sha256, schema_digest, renderer_version, elements, nodes, cells)
    on document_version_totals to dispatch_reader;
