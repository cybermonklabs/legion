-- pgmigrate:non-transactional
-- A full search with a reranker set asks whether one item is queued, once for each issue it sends
-- to the reranker (api/search.go, searchPresentPageAndTail). Without this index that question
-- reads the whole queue, so a backfill's queue would decide the search's read. The worker takes
-- its batch by id (store.DrainSearchItemsQueue) and does not read this index.
--
-- `concurrently` runs outside a transaction, so a build that fails leaves an index marked invalid:
-- the planner then ignores it while every write of the queue still maintains it, and a re-run of
-- `create index concurrently if not exists` would find the name and skip the rebuild, leaving that
-- state for good. So each apply drops the name first. The drop is also concurrent, waits for the
-- reads already open and holds off no write; between the drop and the build a search with a
-- reranker set would read the whole queue, and no deployment sets one (dispatch://INFRA-5542).
-- The queue holds the writes the worker has not taken yet, a table it keeps short, so each build
-- reads a few pages.
drop index concurrently if exists search_items_queue_item;

create index concurrently if not exists search_items_queue_item
  on search_items_queue (kind, item_id);
