-- Drops the BM25 word counts of migration 20261213152844: the table search_items_bm25_counts, the
-- record of its fill search_items_bm25_fill, the two triggers on search_items that wrote the
-- counts, and the three functions only they used. Nothing reads the counts: the read that was to
-- score from them (cybermonklabs/legion#9413) is closed, and the read scores each candidate from
-- its text or from its scan (api/search_bm25.go). Every write of a long search item paid to
-- tokenize its text for a table nobody reads.
--
-- search_items_bm25_config, search_items_bm25_read_config and search_items_bm25_index_matches stay:
-- the index builder reads the configuration through them for every build of a bm25 index
-- (store.searchBM25ConfigLiteralSQL), and the scorer checks an index's reloption with the third.
--
-- Dropping the triggers takes SHARE ROW EXCLUSIVE on search_items, which waits for the table's open
-- writers and holds new ones while this transaction runs, as 20261213152844 did when it made them.
-- lock_timeout bounds the wait, and the runner tries again.
set local lock_timeout = '500ms';

drop trigger if exists search_items_bm25_counts_insert on search_items;
drop trigger if exists search_items_bm25_counts_update on search_items;
drop function if exists search_items_bm25_counts_write();

-- A process of the older build can still run its fill while the deploy rolls. Its reads of these
-- objects then fail, and the leased fill stops that fill for good on the error of its read of done
-- or of its reopen (api/leased_fill.go, store.ErrBM25CountsFillGone) and logs it; a batch that
-- fails is logged and tried again until the process ends. Neither ends the process or touches a
-- search.
drop table if exists search_items_bm25_counts;
drop table if exists search_items_bm25_fill;
drop function if exists search_items_bm25_chunks(text);
drop function if exists search_items_bm25_fingerprint(regconfig);
drop function if exists search_items_bm25_min_bytes();
