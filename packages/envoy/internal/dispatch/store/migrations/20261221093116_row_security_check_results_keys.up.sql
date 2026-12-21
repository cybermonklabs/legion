-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.check_results add constraint check_results_project_key_present check (project_key is not null) not valid;
alter table public.check_results add constraint check_results_target_project_key_present check (target_project_key is not null) not valid;
