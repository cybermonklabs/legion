-- Drops the marks of deleted projects, so each deleted project is in every list again. Run only after
-- every process that reads them has stopped.
-- Locks: ACCESS EXCLUSIVE on project_deletions and on projects while removing foreign-key triggers.
drop table public.project_deletions;
delete from public.schema_migrations where version = 20270102084500;
