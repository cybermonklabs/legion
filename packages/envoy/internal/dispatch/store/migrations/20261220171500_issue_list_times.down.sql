-- 20261220171500_issue_list_times.down.sql
--
-- The rollback an operator runs by hand, with psql -v ON_ERROR_STOP=1 --single-transaction. The
-- release before 20261220171500 reads nothing of what this drops, and issue_list_times holds only
-- copies of issues.updated_at and issues.closed_at, so dropping it loses no data. It deletes the
-- migration's version row, so the next boot of a release that carries the migration applies it
-- again and fills the table.
drop trigger issues_issue_list_times_update on issues;
drop trigger issues_issue_list_times_insert on issues;
drop function issues_issue_list_times();
drop table issue_list_times;
delete from schema_migrations where version = 20261220171500;
