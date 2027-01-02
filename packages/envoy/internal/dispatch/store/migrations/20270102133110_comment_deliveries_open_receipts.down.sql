-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the settling pass then scans comment_deliveries again.
drop index concurrently if exists comment_deliveries_open_receipts;
