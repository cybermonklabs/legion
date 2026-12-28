set local lock_timeout = '500ms';
drop policy dispatch_other_roles on public.github_repository_observations;
drop policy dispatch_row_security on public.github_repository_observations;
alter table public.github_repository_observations disable row level security;
grant select, insert, update, delete on public.github_repository_observations to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on public.github_repository_identity_cursor;
drop policy dispatch_row_security on public.github_repository_identity_cursor;
alter table public.github_repository_identity_cursor disable row level security;
grant select, insert, update, delete on public.github_repository_identity_cursor to dispatch_app, dispatch_open;
