-- 20261209152803_issue_task_progress_rules.down.sql
--
-- The rollback an operator runs by hand, with no process of a release that carries
-- 20261209152803 serving: every writer of such a release stamps a count here in the statement
-- that writes it, and fails while the table is missing. The release before reads and writes none
-- of the table, so rolling back past 20261209152803 is an image rollback alone
-- (internal/dispatch/store/README.md, "Rolling releases"), and this drops nothing else. It drops
-- the table and deletes the migration's version row, so the next boot of a release that carries
-- it creates the table again, empty, and that release's reconciliation then counts every issue
-- again. It is one statement, so
-- the drop and the delete are one transaction however it is run.
do $$
begin
	drop table issue_task_progress_rules;
	delete from schema_migrations where version = 20261209152803;
end $$;
