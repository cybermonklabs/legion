-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its own,
-- and the task progress loop's read of the stamps of another rule then reads the whole table.
drop index concurrently if exists issue_task_progress_rules_rule;
