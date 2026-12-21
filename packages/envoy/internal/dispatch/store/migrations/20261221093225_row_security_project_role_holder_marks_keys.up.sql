-- Apply the same stored-key test to reads and writes.
alter policy viewer on public.project_role_holder_marks
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
