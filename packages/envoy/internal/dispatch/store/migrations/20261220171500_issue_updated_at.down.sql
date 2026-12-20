-- 20261220171500_issue_updated_at.down.sql
--
-- The rollback an operator runs by hand, with psql -v ON_ERROR_STOP=1 --single-transaction. The
-- release before 20261220171500 reads nothing of what this drops, and issue_updated_at holds only a
-- copy of issues.updated_at, so dropping it loses no data. It deletes the migration's version row,
-- so the next boot of a release that carries the migration applies it again and fills the table.
drop trigger issues_issue_updated_at_update on issues;
drop trigger issues_issue_updated_at_insert on issues;
drop function issues_issue_updated_at();
drop table issue_updated_at;
delete from schema_migrations where version = 20261220171500;
