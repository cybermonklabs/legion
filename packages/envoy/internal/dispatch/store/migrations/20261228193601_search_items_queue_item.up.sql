-- pgmigrate:non-transactional
-- A full search with a reranker set asks whether one item is queued, once for each issue it sends
-- to the reranker (api/search.go, searchPresentPageAndTail). Without this index that question
-- reads the whole queue, so a backfill's queue would decide the search's read. The worker takes
-- its batch by id (store.DrainSearchItemsQueue). It reads this index only to find an item whose
-- write the time limit ended alone, and move that item to the queue's end
-- (store.moveSearchItemToQueueEndQuery).
--
-- The build runs outside a transaction and leaves an INVALID index of this name if it fails or is
-- killed. The runner recovers that itself: before each attempt it drops an INVALID index of the
-- migration's own name on this table and builds again (pgmigrate.Locking.dropOwnLeftover), and a
-- failed attempt records no version, so the next boot retries. The queue holds the writes the
-- worker has not taken yet, a table it keeps short, so each build reads a few pages.
create index concurrently if not exists search_items_queue_item
  on search_items_queue (kind, item_id);
