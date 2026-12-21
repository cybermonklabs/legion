-- Apply the same stored-key test to reads and writes.
alter policy viewer on public.projects
	using (key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (key = any ((select public.dispatch_viewer_projects())::text[]));
