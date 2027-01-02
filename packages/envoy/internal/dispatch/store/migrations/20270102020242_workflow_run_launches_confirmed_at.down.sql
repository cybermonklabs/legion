-- 20270102020242_workflow_run_launches_confirmed_at.down.sql
--
-- Roll every image back past the release that reads the column first.
-- Locks: ACCESS EXCLUSIVE on workflow_run_launches, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
alter table public.workflow_run_launches drop column confirmed_at;
delete from public.schema_migrations where version = 20270102020242;
