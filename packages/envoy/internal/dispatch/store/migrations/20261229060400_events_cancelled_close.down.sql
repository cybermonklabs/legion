-- Run by hand outside a transaction. An image rollback can leave this index in place: it holds
-- cancelled closes alone, and no older build needs it. Without it no answer changes, but a block of
-- the issue list reads the close of each of its done issues from the heap again.
-- Its migration version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_cancelled_close;
