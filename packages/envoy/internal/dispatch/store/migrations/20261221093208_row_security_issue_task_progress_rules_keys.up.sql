-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.issue_task_progress_rules add constraint issue_task_progress_rules_project_key_present check (project_key is not null) not valid;
