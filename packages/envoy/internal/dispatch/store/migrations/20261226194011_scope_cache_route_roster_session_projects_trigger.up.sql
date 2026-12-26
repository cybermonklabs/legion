-- Mapping changes name exact sessions. Expiry remains a DB-now input of each reader,
-- so unchanged roster renewal appends no fact and rebuilds no unrelated row.
set local lock_timeout = '500ms';

create trigger scope_cache_route_roster_session_projects after insert or update or delete on public.route_roster_session_projects
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_route_roster_session_projects_truncate after truncate on public.route_roster_session_projects
  for each statement execute function public.scope_cache_truncated();
alter table public.route_roster_session_projects enable always trigger scope_cache_route_roster_session_projects;
alter table public.route_roster_session_projects enable always trigger scope_cache_route_roster_session_projects_truncate;
