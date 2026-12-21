-- Apply the same stored-key test to reads and writes.
alter table public.search_text_versions_spec alter column project_key set not null;
alter policy viewer on public.search_text_versions_spec
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
