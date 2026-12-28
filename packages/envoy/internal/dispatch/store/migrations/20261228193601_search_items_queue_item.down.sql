-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and a reranked search's check of whether an item is queued, and the worker's move of an
-- item to the queue's end, then read the whole queue.
drop index concurrently if exists search_items_queue_item;
