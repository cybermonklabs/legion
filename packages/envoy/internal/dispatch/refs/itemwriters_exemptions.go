package refs

//itemwriters:exempt ["comment_nodes.go", "Queue", "the owner lock of every comment it names, which each of its callers takes before it reads the rows (LockCommentOwners): the backfill's comment batch (graphcensus's writeCommentBatch) and the block-index tick's read of the events after its cursor (docs' readEventsAfterCursor)"]
//itemwriters:exempt ["item_blocks.go", "clearItemWindowsOwed", "the item's owner lock, which the window arm takes (LockItemOwner) and the post delete that queues TombstoneItem holds (api's clearDeletedPostBody)"]
//itemwriters:exempt ["item_blocks.go", "markItemBlocksOwed", "the item's owner lock, which the window arm takes (LockItemOwner)"]
//itemwriters:exempt ["item_blocks.go", "queueBlockRefs", "the item's owner lock, which the caller holds (LockItemOwner, readSourceUnderOwner, or the writing route's own); its tables are the item's block and block-ref tables, no item row"]
//itemwriters:exempt ["item_blocks.go", "queueBlocks", "the item's owner lock, which the caller holds (LockItemOwner, readSourceUnderOwner, or the writing route's own); its tables are the item's block and block-text tables, no item row"]
//itemwriters:exempt ["item_blocks.go", "queueRecordIndexed", "the item's owner lock, which the caller holds (LockItemOwner, readSourceUnderOwner, or the writing route's own)"]
//itemwriters:exempt ["item_blocks.go", "queueStateLock", "the item's owner lock, which the caller holds (LockItemOwner, readSourceUnderOwner, or the writing route's own)"]
//itemwriters:exempt ["item_blocks.go", "TombstoneItem", "the post's owner lock, which the delete that queues it holds (api's clearDeletedPostBody); its tables are the item's block and block-text tables, no item row, and the state row it stamps is clearItemWindowsOwed's"]
//itemwriters:exempt ["rebuild.go", "RebuildAll", "none, which is rebuild-refs' exception: it raises the owed markers of every comment, message and ask so the index re-derives them, and writes no item row and no other column of a state row. It is an operator's command over the whole table, which no owner lock covers"]
//itemwriters:exempt ["rebuild.go", "settleOwedStatement", "the source's owner lock, which the drain holds when it settles a row (stillOwed); its table is an owed queue, no item row"]
//itemwriters:exempt ["refs.go", "queueStamp", "the source's owner lock, which every caller holds before its write phase; its tables are refs and the item block-ref tables, no item row"]
