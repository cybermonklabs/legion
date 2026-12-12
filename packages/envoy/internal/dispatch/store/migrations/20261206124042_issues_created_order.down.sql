-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. No constraint depends on this performance index; dropping it
-- leaves creation-order reads correct, with a sort in place of the index scan.
drop index concurrently if exists issues_created_order;
