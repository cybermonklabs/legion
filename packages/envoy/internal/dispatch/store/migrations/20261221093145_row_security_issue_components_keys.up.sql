-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.issue_components add constraint issue_components_project_key_present check (project_key is not null) not valid;
