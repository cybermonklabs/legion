set local lock_timeout = '500ms';
alter table public.branch_commits drop column on_default_branch;
delete from public.schema_migrations where version = 20261230220005;
