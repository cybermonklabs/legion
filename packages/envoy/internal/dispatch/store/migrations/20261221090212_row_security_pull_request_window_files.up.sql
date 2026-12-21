-- The changed-file list belongs to a repository's pull request (class R-repo).
-- The wrappers admit every row until the repository policy changes.
alter table public.pull_request_window_files enable row level security;
create policy viewer on public.pull_request_window_files for all to dispatch_app
	using (public.dispatch_rule_r_repo(repo))
	with check (public.dispatch_rule_r_repo(repo));
create policy other_roles on public.pull_request_window_files for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.pull_request_window_files as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_r_repo(repo));
