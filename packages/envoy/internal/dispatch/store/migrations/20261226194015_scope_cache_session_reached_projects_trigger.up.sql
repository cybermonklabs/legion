-- A late deferred made-private writer appends its fact without taking dependency locks
-- after an existing watermark lock. The fact becomes visible with the changed access row.
set local lock_timeout = '500ms';

create trigger scope_cache_session_reached_projects after insert or update or delete on public.session_reached_projects
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_session_reached_projects_truncate after truncate on public.session_reached_projects
  for each statement execute function public.scope_cache_truncated();
alter table public.session_reached_projects enable always trigger scope_cache_session_reached_projects;
alter table public.session_reached_projects enable always trigger scope_cache_session_reached_projects_truncate;
