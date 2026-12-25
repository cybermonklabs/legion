-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and an after read then reads the touched posts' receipts along events_pkey.
drop index concurrently if exists events_delivery_receipts;
