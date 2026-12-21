-- Apply the same stored-key test to reads and writes.
alter table public.user_issue_state alter column project_key set not null;
alter policy viewer on public.user_issue_state
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
