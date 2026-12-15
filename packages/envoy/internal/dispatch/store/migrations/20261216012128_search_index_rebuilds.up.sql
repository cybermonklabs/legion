-- 20261216012128_search_index_rebuilds.up.sql — when each search index was last rebuilt.
--
-- The bm25 compaction (api.RunBM25Compaction) rebuilds a bm25 index of search_items concurrently
-- once its merge debt reaches a threshold: a debt of 8 at most once in 24 hours, or of 48 at most
-- once in 6 hours. The windows have to hold across a restart and across the processes of a roll,
-- which share no memory, so each rebuild that finishes records its end here
-- (store.RebuildSearchIndex), on the database's clock, and the loop reads the rows before it
-- starts one (store.SearchIndexesRebuiltWithin).
--
-- A new table, which no statement of the release before reads or writes: that release rebuilds
-- nothing. It takes no lock on an existing table.
create table search_index_rebuilds (
  index_name text primary key,
  rebuilt_at timestamptz not null
);
