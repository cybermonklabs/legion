-- Apply the same stored-key test to reads and writes.
alter policy viewer on public.legion_event_cursors
	using (project = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project = any ((select public.dispatch_viewer_projects())::text[]));
