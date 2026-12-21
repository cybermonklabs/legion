-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.issue_resolved add constraint issue_resolved_project_key_present check (project_key is not null) not valid;
