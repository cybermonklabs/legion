-- pgmigrate:non-transactional
-- A full search with a reranker set asks whether one item is queued, once for each issue it sends
-- to the reranker (api/search.go, searchPresentPageAndTail). Without this index that question
-- reads the whole queue, so a backfill's queue would decide the search's read. The worker takes
-- its batch by id (store.DrainSearchItemsQueue) and does not read this index.
create index concurrently if not exists search_items_queue_item
  on search_items_queue (kind, item_id);
