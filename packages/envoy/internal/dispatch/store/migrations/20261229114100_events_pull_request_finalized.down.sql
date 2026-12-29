-- Run by hand outside a transaction. An image rollback can leave this index in place, since it changes
-- no answer. Without it, the write of a first or changed default branch looks through all events of
-- an issue for each finished pull request, which takes minutes for thousands of them, and that write
-- has 15 seconds. Its migration version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_pull_request_finalized;
