-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.issue_sessions add constraint issue_sessions_project_key_present check (project_key is not null) not valid;
