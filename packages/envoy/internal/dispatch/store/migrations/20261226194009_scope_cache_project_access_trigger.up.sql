-- Both old and new grant principals can affect the people tied to consulted sessions.
set local lock_timeout = '500ms';

create trigger scope_cache_project_access after insert or update or delete on public.project_access
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_project_access_truncate after truncate on public.project_access
  for each statement execute function public.scope_cache_truncated();
alter table public.project_access enable always trigger scope_cache_project_access;
alter table public.project_access enable always trigger scope_cache_project_access_truncate;
