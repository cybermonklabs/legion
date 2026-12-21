-- Apply the same stored-key test to reads and writes.
alter table public.issue_task_progress_rules alter column project_key set not null;
alter policy viewer on public.issue_task_progress_rules
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
