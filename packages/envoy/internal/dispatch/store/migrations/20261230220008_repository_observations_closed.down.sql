set local lock_timeout = '500ms';
lock table public.github_repository_identity_cursor, public.github_repository_observations in access exclusive mode nowait;
drop policy dispatch_other_roles on public.github_repository_identity_cursor;
drop policy dispatch_row_security on public.github_repository_identity_cursor;
alter table public.github_repository_identity_cursor disable row level security;
drop policy dispatch_other_roles on public.github_repository_observations;
drop policy dispatch_row_security on public.github_repository_observations;
alter table public.github_repository_observations disable row level security;
