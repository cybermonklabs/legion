-- Run by hand outside a transaction. An image rollback can leave this index in place: it holds
-- delivery receipts alone, and an older build does not read it. Without it no past-time answer
-- changes, but the comments of a large issue and an agent's answers at a past time do not finish.
-- Its migration version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_comment_receipts;
