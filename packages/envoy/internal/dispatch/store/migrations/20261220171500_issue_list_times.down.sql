-- 20261220171500_issue_list_times.down.sql
--
-- The rollback an operator runs by hand, with psql -v ON_ERROR_STOP=1 --single-transaction. The
-- release before 20261220171500 reads nothing of what this drops, and issue_list_times holds only
-- copies of issues.updated_at and issues.closed_at, so dropping it loses no data. It deletes the
-- migration's version row, so the next boot of a release that carries the migration applies it
-- again and fills the table. It deletes the row of 20261228150000_dispatch_reader_issue_list_columns
-- too: that migration grants the read role the table's columns, each of its grants can be repeated,
-- and while its row stays, the table that boot makes is unreadable to dispatch_reader.
drop trigger issues_issue_list_times_update on issues;
drop trigger issues_issue_list_times_insert on issues;
drop function issues_issue_list_times();
drop table issue_list_times;
delete from schema_migrations where version in (20261220171500, 20261228150000);
