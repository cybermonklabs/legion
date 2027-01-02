-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script.
drop index concurrently if exists workflow_run_launches_placement_pull_request;
