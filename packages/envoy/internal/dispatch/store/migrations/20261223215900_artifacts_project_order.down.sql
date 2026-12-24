-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and a page of one project's artifacts then reads every row of artifacts again.
drop index concurrently if exists artifacts_project_order;
