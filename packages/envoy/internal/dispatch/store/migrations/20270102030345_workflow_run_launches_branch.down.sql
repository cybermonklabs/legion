-- 20270102030345_workflow_run_launches_branch.down.sql
--
-- Roll every image back past the release that reads the column first.
-- Locks: ACCESS EXCLUSIVE on workflow_run_launches, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
alter table public.workflow_run_launches drop column branch;
delete from public.schema_migrations where version = 20270102030345;
