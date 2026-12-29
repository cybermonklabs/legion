-- When an indexing last wrote a block text of the document (refs' BlockIndexing.Queue): the now() of
-- its transaction. An indexing can write a text at a version that is days old, under a new block
-- grammar or where the index comes late, and no version tells the block text compaction of it. Its
-- short pass reads the documents whose texts were written since (refs' ChangedBlockTexts).
--
-- A nullable column with no default rewrites no row. Null is a document that no build with this
-- column has written a text of; the pass over the whole table finds the past texts of such a
-- document. The previous release neither reads nor writes the column.
-- An image rollback leaves the column in place; no down migration is needed.
alter table document_block_versions add column texts_written_at timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (texts_written_at) on public.document_block_versions to dispatch_reader;
  end if;
end $$;
