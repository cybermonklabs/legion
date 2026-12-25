-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Dropping the index leaves the read of a broadcast's copies
-- with no index of its own; a replay that probes the index by name finds none.
drop index concurrently if exists comments_broadcast_position;
