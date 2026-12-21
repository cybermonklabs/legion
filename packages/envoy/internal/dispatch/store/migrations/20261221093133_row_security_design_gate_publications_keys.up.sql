-- Apply the same stored-key test to reads and writes.
alter table public.design_gate_publications alter column project_key set not null;
alter policy viewer on public.design_gate_publications
	using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[]));
