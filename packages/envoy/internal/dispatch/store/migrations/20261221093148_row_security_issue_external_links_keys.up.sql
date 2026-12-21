-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.issue_external_links add constraint issue_external_links_project_key_present check (project_key is not null) not valid;
