-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. The merge-through join then takes its id arm without an index.
drop index concurrently if exists pull_request_heads_repository_head;
