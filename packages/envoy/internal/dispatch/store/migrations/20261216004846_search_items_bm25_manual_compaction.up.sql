-- 20261216004846_search_items_bm25_manual_compaction.up.sql — each bm25 index of search_items
-- compacts only when Dispatch's compaction loop asks it to, never inside a write.
--
-- pg_textsearch 1.5.1 compacts a bm25 index `inline` by default: the insert that finds the index's
-- memtable at 64 pages writes it out as a level-0 segment and then runs one compaction pass in the
-- same statement (its README, "Compaction"). The search items worker is the only writer of
-- search_items, so each pass ran inside one of the worker's batches, and no setting Cloud SQL
-- offers bounds a pass. On a burst of 500 changed 12 KB documents drained at a 400 KB budget, with
-- shared buffers emptied before each batch, a batch read 1,230-2,795 pages under inline compaction
-- and 615-1,096 under manual. `manual` leaves the debt to explicit maintenance:
-- api.RunBM25Compaction runs bm25_compact_step on each index in a transaction of its own under a
-- 2 s statement_timeout, and rebuilds concurrently an index whose larger merges never fit in it.
--
-- An index store.BuildSearchIndexes has not built yet takes the option from its build statement
-- (store's searchIndexes), so `if exists` passes over it here.
--
-- ALTER INDEX ... SET (compaction = ...) takes SHARE UPDATE EXCLUSIVE on the index alone
-- (pg_textsearch's src/mod.c registers the option with that lock) and writes one pg_class row; it
-- reads and rewrites no row of the table or of the index. No read or write of search_items
-- conflicts with that lock, and none queues behind the alter while it waits for it. The runner
-- first takes SHARE UPDATE EXCLUSIVE on search_items for every form of alter index
-- (cmd/dispatch/README.md, "Database migrations"), under its two-second first lock timeout, and
-- each alter waits under its default lock timeout; a background build or rebuild of a search index
-- holds that lock on the table for as long as it runs, so the runner tries again within its retry
-- budget, as for any migration that touches search_items.
--
-- The release before this one never calls bm25_compact_step: under it each spill of a manual
-- index adds a level-0 segment that nothing merges, so a search reads more segments; no write
-- fails, since pg_textsearch refuses a spill only at 65,535 level-0 segments. The .down.sql sets the
-- indexes back to inline, for a rollback to that release.
alter index if exists search_items_bm25 set (compaction = 'manual');
alter index if exists search_items_bm25_ask set (compaction = 'manual');
alter index if exists search_items_bm25_comment set (compaction = 'manual');
alter index if exists search_items_bm25_document set (compaction = 'manual');
alter index if exists search_items_bm25_issue set (compaction = 'manual');
alter index if exists search_items_bm25_message set (compaction = 'manual');
alter index if exists search_items_name_bm25 set (compaction = 'manual');
alter index if exists search_items_name_bm25_document set (compaction = 'manual');
alter index if exists search_items_name_bm25_issue set (compaction = 'manual');
