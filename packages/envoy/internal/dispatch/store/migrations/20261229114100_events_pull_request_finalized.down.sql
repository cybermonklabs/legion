-- Run by hand outside a transaction. An image rollback can leave this index in place, since it changes
-- no answer. Without it, a repository with thousands of finished pull requests gets no default branch.
-- Its migration version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_pull_request_finalized;
