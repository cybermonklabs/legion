-- 20261209152803_issue_task_progress_rules.down.sql
--
-- The rollback an operator runs by hand, with no process of a release that carries
-- 20261209152803 serving: every writer of such a release stamps a count here in the statement
-- that writes it, and fails while the table is missing. The release before reads and writes none
-- of the table, so rolling back past 20261209152803 needs only an image rollback
-- (internal/dispatch/store/README.md, "Rolling releases"); this script takes the table away as well.
--
-- It refuses, changing nothing, while schema_migrations records 20261222114406, 20261222114407 or
-- 20261222114408, and while the function task_progress_owe(), which 20261222114406 makes, exists
-- whatever schema_migrations records. That function reads this table, and the deferred triggers of
-- the other two run it at the commit of every insert into issues and artifact_versions, so with the
-- table gone each such commit would fail; a trigger cannot outlive the function it runs, so the
-- function's presence covers the triggers too. Postgres tracks no dependency of a PL/pgSQL body on
-- the tables it reads, so the script checks the function by name. Their rollback scripts run first:
-- 20261222114408's, then 20261222114407's, then 20261222114406's.
--
-- It drops the table, and with it 20261222114405's index on the table, and deletes the version rows
-- of 20261209152803, 20261222114405 and the seed, 20261222114409. So the next boot of a release that
-- carries them creates the table again, empty, builds the index again and runs the seed again, which
-- owes every issue, since no count has a stamp any more; the task progress loop then counts each
-- issue it owes. It is one statement, so the check, the drop and the delete are one transaction
-- however it is run.
do $$
declare
	readers text;
begin
	select string_agg(version::text, ', ' order by version desc) into readers
	from schema_migrations
	where version in (20261222114406, 20261222114407, 20261222114408);
	if readers is not null then
		raise exception 'schema_migrations records %, the task progress triggers and the function they run, which reads issue_task_progress_rules: run the rollback scripts 20261222114408_task_progress_owe_issues.down.sql, then 20261222114407_task_progress_owe_versions.down.sql, then 20261222114406_task_progress_owe.down.sql first', readers;
	end if;
	if to_regprocedure('task_progress_owe()') is not null then
		raise exception 'the function task_progress_owe(), which reads issue_task_progress_rules, still exists though schema_migrations records none of 20261222114406, 20261222114407 and 20261222114408: run the rollback scripts 20261222114408_task_progress_owe_issues.down.sql, then 20261222114407_task_progress_owe_versions.down.sql, then 20261222114406_task_progress_owe.down.sql first';
	end if;
	drop table issue_task_progress_rules;
	delete from schema_migrations where version in (20261209152803, 20261222114405, 20261222114409);
end $$;
