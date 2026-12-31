-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the near-copy gate then reads search_items_queue in whole for each test of an item.
drop index concurrently if exists search_items_queue_kind_item_id;
