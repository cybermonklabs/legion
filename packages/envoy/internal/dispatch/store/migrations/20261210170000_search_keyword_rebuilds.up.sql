-- owner: search
-- 20261210170000_search_keyword_rebuilds.up.sql — the record of the keyword indexes' scheduled
-- rebuilds.
--
-- A keyword index's word statistics may still count a row that left a reader's access or was
-- deleted until the index is rebuilt on its normal schedule (spec R2's exception). One process
-- at a time rebuilds each bm25 index of the keyword table's partitions with REINDEX INDEX
-- CONCURRENTLY on a fixed schedule (api.RunSearchKeywordRebuild), and writes one row here for
-- each index it keeps: when it first saw the index, and the start, end and outcome of its newest
-- rebuild. The schedule counts from these rows, so a restart or a change of holder does not
-- rebuild every index again, and a test reads them as the evidence that a rebuild completed.
--
-- The rows are bounded by the indexes: one row an index, keyed by its schema-qualified name,
-- which REINDEX INDEX CONCURRENTLY keeps, and the job deletes the row of an index the catalog no
-- longer lists.
--
-- It creates one table and nothing else, so it locks no existing table and commits in
-- milliseconds.
create table public.search_keyword_rebuilds (
  index_name text primary key,
  table_name text not null,
  outcome text not null check (outcome in ('seen', 'running', 'done', 'failed')),
  observed_at timestamptz not null,
  started_at timestamptz,
  finished_at timestamptz,
  error text
);
