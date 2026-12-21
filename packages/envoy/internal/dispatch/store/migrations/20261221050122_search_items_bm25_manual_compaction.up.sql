-- 20261221050122_search_items_bm25_manual_compaction.up.sql
--
-- Sets compaction = 'manual' on the nine bm25 indexes of search_items, so a write that spills an
-- index's memtable no longer runs a compaction pass inside its own transaction. The store's
-- compactor (store.CompactSearchIndex, run by api.RunSearchIndexCompaction in every process) runs
-- those passes instead, each in a transaction of its own under an advisory key of its own
-- (store.SearchIndexCompactionKey), never under the search items lock.
--
-- Why. pg_textsearch 1.5.1's default, compaction = 'inline', has the backend that spilled run one
-- compaction pass right after the spill (src/access/build.c, tp_apply_compaction_policy), still
-- inside the writer's transaction. Every writer of search_items holds the search items lock until
-- it commits (store's lockSearchItemsQuery): the worker's batches, the fill's, and any refresh. So a
-- pass of seconds held that lock for seconds, and the worker's next batch, which carries every
-- person's write into search, waited behind it. On a production-shaped copy, a refresh-like pass
-- rewriting the issue rows 50 at a time for 22 minutes held the lock up to 43.3 s through an inline
-- merge of search_items_bm25, and a worker write waited up to 42.8 s for its row; with the passes
-- run outside the lock instead, 2.6 s and 2.3 s, while those passes took up to 68 s each. The pull
-- request that adds this migration has the measurement. pg_textsearch's 'background' mode also
-- moves the pass out of the writer, but needs pg_durable, which Cloud SQL does not offer.
--
-- The option is read at each spill, from the index, in every backend: once this commits, a write
-- of any build spills without compacting, a process of the release before this one included. The
-- indexes are built by store.BuildSearchIndexes after the migrations, not by a migration
-- (store/search_indexes.go), and its statements carry the option, so an index built or rebuilt
-- later has it too. On a database where they are not built yet, as every new one, each statement
-- here finds no index and does nothing (if exists). The option is pg_textsearch's from 1.5.0; every
-- image of this repository builds 1.5.1, the version production runs.
--
-- Lock and cost. ALTER INDEX ... SET takes SHARE UPDATE EXCLUSIVE on the index it names, the lock
-- pg_textsearch registers for the option (src/mod.c), beside the ACCESS SHARE its opening of the
-- index takes, and nothing on search_items above ACCESS SHARE
-- (TestTheManualCompactionMigrationBlocksNoWriteOrSearch reads them in pg_locks). Neither conflicts
-- with a read or a write of the table: a scan takes ACCESS SHARE on the index and a write ROW
-- EXCLUSIVE, and neither waits for it, nor does a compaction pass (ROW EXCLUSIVE) or an autovacuum
-- (ROW EXCLUSIVE on each index). It waits only for a REINDEX, a DROP INDEX or another ALTER of the
-- same index. It rewrites nothing; it changes nine rows of pg_class, in milliseconds.
--
-- Rollback. The release before this one has no compactor, and the option stays on the indexes when
-- its image is rolled back to: its writes would spill without compacting and nothing would compact,
-- so each spill would leave one more level-0 segment for every search to read. During a roll, the
-- process of this release compacts for both. Once no process of this release serves, run the
-- .down.sql beside this file (`psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`): it resets
-- the option to pg_textsearch's default on each index, taking the same locks at the same cost as
-- this file, and deletes this version's row, so a later boot of a release with the compactor sets
-- the option again. The level 0 left meanwhile is compacted by the next spills of each index, one
-- pass a spill, as inline mode does.
alter index if exists search_items_name_bm25_issue set (compaction = 'manual');
alter index if exists search_items_name_bm25_document set (compaction = 'manual');
alter index if exists search_items_name_bm25 set (compaction = 'manual');
alter index if exists search_items_bm25_ask set (compaction = 'manual');
alter index if exists search_items_bm25_message set (compaction = 'manual');
alter index if exists search_items_bm25_issue set (compaction = 'manual');
alter index if exists search_items_bm25_comment set (compaction = 'manual');
alter index if exists search_items_bm25_document set (compaction = 'manual');
alter index if exists search_items_bm25 set (compaction = 'manual');
