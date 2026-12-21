-- Apply the same stored-key test to reads and writes.
alter table public.issue_links alter column project_key set not null;
alter table public.issue_links alter column target_project_key set not null;
alter policy viewer on public.issue_links
	using ((project_key = any ((select public.dispatch_viewer_projects())::text[])) and (target_project_key is null or target_project_key = any ((select public.dispatch_viewer_projects())::text[])))
	with check ((project_key = any ((select public.dispatch_viewer_projects())::text[])) and (target_project_key is null or target_project_key = any ((select public.dispatch_viewer_projects())::text[])));
