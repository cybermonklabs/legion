-- Apply the same stored-key test to reads and writes.
alter table public.issue_role_session_holders alter column project_key set not null;
alter policy viewer on public.issue_role_session_holders
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
