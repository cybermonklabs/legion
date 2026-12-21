-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.issue_links add constraint issue_links_project_key_present check (project_key is not null) not valid;
alter table public.issue_links add constraint issue_links_target_project_key_present check (target_project_key is not null) not valid;
