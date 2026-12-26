-- The presence of the fill marker changes the session rule, not project-only sources.
set local lock_timeout = '500ms';

create trigger scope_cache_session_projects_filled after insert or update or delete on public.session_projects_filled
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_session_projects_filled_truncate after truncate on public.session_projects_filled
  for each statement execute function public.scope_cache_truncated();
alter table public.session_projects_filled enable always trigger scope_cache_session_projects_filled;
alter table public.session_projects_filled enable always trigger scope_cache_session_projects_filled_truncate;
