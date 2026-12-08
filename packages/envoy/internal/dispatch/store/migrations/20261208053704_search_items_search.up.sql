-- pgmigrate:non-transactional
-- 20261208053704_search_items_search.up.sql — the GIN index of search_items' vector, built
-- concurrently, which search's count of its matches reads (api/search.go, searchMatchCountSQL).
--
-- The bm25 index (20261208053703) answers the best matches in score order and stops; it does not
-- count them. Search's answer still says how many items match, so a count reads the matches of the
-- query's words through this index, up to contracts.SearchTotalCap, rather than through a scan of
-- the whole table. The same index serves the phrase and -word conditions a query writes: search
-- applies them to its candidates with `search @@ tsquery`. fastupdate is off, as on
-- search_text_versions_search (20261120021308): a search never scans a pending list beside the
-- index, and no write of the worker's (store.DrainSearchItemsQueue) pays to empty one.
--
-- What it costs at boot, why it is exempt from the census's size limit, and what a failed build
-- leaves are 20261206023337_embeddings_cosine_message_block's.
create index concurrently if not exists search_items_search
    on search_items using gin (search) with (fastupdate = off);
