-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.user_issue_state add constraint user_issue_state_project_key_present check (project_key is not null) not valid;
