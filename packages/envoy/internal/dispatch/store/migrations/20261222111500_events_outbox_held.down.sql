-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing but this release's outbox reads this index, so it can
-- be dropped on its own once no process of this release serves; a held record then waits unread
-- until a release that reads it serves again.
drop index concurrently if exists events_outbox_held;
