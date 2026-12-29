-- Only the server reads the evidence of a repository's names, so a request holds no right on it.
set local lock_timeout = '500ms';
lock table public.github_repository_identity_cursor, public.github_repository_observations in access exclusive mode nowait;
alter table public.github_repository_observations enable row level security;
create policy dispatch_row_security on public.github_repository_observations to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_observations using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.github_repository_observations from dispatch_app;
alter table public.github_repository_identity_cursor enable row level security;
create policy dispatch_row_security on public.github_repository_identity_cursor to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_identity_cursor using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.github_repository_identity_cursor from dispatch_app;
