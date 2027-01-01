-- Run by hand outside a transaction. Without this index a person's declines are found by a read of
-- every row of asks, and are the same. The version stays recorded, so no boot builds it again.
drop index concurrently if exists asks_declined_by;
