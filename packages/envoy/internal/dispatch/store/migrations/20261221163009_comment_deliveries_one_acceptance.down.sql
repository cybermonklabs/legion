-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Without the index a comment's second take is refused only by
-- the take's own check.
drop index concurrently if exists comment_deliveries_one_acceptance;
