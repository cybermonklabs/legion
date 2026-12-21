-- Apply the same stored-key test to reads and writes.
alter policy viewer on public.architecture_snapshots
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
