-- Run by hand before an image rollback to a release without api.RunBM25Compaction: that release
-- never calls bm25_compact_step, so a manual index's level 0 would grow by a segment at each spill
-- until this runs. Inline compaction runs a pass inside the spilling write again, in the search
-- items worker's batch, as before 20261216004846. Each alter takes SHARE UPDATE EXCLUSIVE on its
-- index alone. A rebuilt index keeps whatever compaction its options name, so this covers every
-- one of them; a later build takes the option from that release's own statements.
alter index if exists search_items_bm25 set (compaction = 'inline');
alter index if exists search_items_bm25_ask set (compaction = 'inline');
alter index if exists search_items_bm25_comment set (compaction = 'inline');
alter index if exists search_items_bm25_document set (compaction = 'inline');
alter index if exists search_items_bm25_issue set (compaction = 'inline');
alter index if exists search_items_bm25_message set (compaction = 'inline');
alter index if exists search_items_name_bm25 set (compaction = 'inline');
alter index if exists search_items_name_bm25_document set (compaction = 'inline');
alter index if exists search_items_name_bm25_issue set (compaction = 'inline');
