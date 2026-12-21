-- 20261221050122_search_items_bm25_manual_compaction.down.sql
--
-- The rollback an operator runs by hand once every process serves a release before
-- 20261221050122, which has no compactor: it resets compaction on the nine bm25 indexes of
-- search_items to pg_textsearch's default, inline, so each spill compacts in the writer again, as it
-- did before. Without it the option stays 'manual' after the image's rollback, and with no process
-- compacting, every spill leaves one more level-0 segment for each search to read. It deletes the
-- migration's version row last, so the next boot of a release that carries 20261221050122 sets the
-- option again. Run it with `psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`.
--
-- Each reset takes the locks the up file's statements take, SHARE UPDATE EXCLUSIVE on its index and
-- nothing on search_items above ACCESS SHARE, so it waits for no read and no write of the table, and
-- rewrites nothing. An index that is not there is passed over.
alter index if exists search_items_name_bm25_issue reset (compaction);
alter index if exists search_items_name_bm25_document reset (compaction);
alter index if exists search_items_name_bm25 reset (compaction);
alter index if exists search_items_bm25_ask reset (compaction);
alter index if exists search_items_bm25_message reset (compaction);
alter index if exists search_items_bm25_issue reset (compaction);
alter index if exists search_items_bm25_comment reset (compaction);
alter index if exists search_items_bm25_document reset (compaction);
alter index if exists search_items_bm25 reset (compaction);
delete from schema_migrations where version = 20261221050122;
