-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its own, and a
-- page of a project's artifacts then sorts every artifact of the project again. The background job of a
-- process whose roles include `worker` builds it again while the release it runs still declares it.
drop index concurrently if exists artifacts_project_created_order;
