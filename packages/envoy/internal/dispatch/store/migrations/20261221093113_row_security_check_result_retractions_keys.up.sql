-- Install the key constraints without validating the existing heap under the DDL lock.
set local lock_timeout = '500ms';
lock table public.check_results in share row exclusive mode;
alter table public.check_result_retractions add constraint check_result_retractions_result_projects_fkey
	foreign key (result_id, project_key, target_project_key) references public.check_results (id, project_key, target_project_key) on delete cascade on update cascade not valid;
alter table public.check_result_retractions add constraint check_result_retractions_project_key_present check (project_key is not null) not valid;
alter table public.check_result_retractions add constraint check_result_retractions_target_project_key_present check (target_project_key is not null) not valid;
