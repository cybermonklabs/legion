-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its own, and a
-- page of an issue's artifacts then sorts every artifact of the issue again. The background job of a
-- process whose roles include `worker` builds it again while the release it runs still declares it.
drop index concurrently if exists artifacts_issue_created_order;
