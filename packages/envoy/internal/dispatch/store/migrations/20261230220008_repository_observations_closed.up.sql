-- No request reads the names that GitHub reported for a repository. The second policy keeps the rows for every other login,
-- a dump of the database among them.
set local lock_timeout = '500ms';
lock table public.github_repository_identity_cursor, public.github_repository_observations in access exclusive mode nowait;
alter table public.github_repository_observations enable row level security;
create policy dispatch_row_security on public.github_repository_observations to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_observations using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
alter table public.github_repository_identity_cursor enable row level security;
create policy dispatch_row_security on public.github_repository_identity_cursor to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_identity_cursor using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
