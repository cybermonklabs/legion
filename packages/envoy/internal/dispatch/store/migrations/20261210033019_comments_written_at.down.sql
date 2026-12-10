-- Run by hand outside a transaction. Nothing in this release reads the index, so rolling back past
-- it is an image rollback alone.
drop index concurrently if exists comments_written_at;
