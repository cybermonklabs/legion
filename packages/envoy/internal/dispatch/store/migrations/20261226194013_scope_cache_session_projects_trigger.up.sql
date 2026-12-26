-- Direct and older writers leave the same session fact as the current server.
set local lock_timeout = '500ms';

create trigger scope_cache_session_projects after insert or update or delete on public.session_projects
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_session_projects_truncate after truncate on public.session_projects
  for each statement execute function public.scope_cache_truncated();
alter table public.session_projects enable always trigger scope_cache_session_projects;
alter table public.session_projects enable always trigger scope_cache_session_projects_truncate;
