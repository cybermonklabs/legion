-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. The landing read then takes its id arm without an index.
drop index concurrently if exists pull_request_heads_merged_repository_head_ref;
