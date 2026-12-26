-- Project existence/visibility changes the session rule's private-project mode; ownership
-- changes the tied owner's grants. Neither fact invalidates unrelated project-only rows.
set local lock_timeout = '500ms';

create trigger scope_cache_projects after insert or delete on public.projects
  for each row execute function public.scope_cache_access_written();
create trigger scope_cache_projects_update after update on public.projects
  for each row when ((old.key,old.visibility,old.owner) is distinct from (new.key,new.visibility,new.owner))
  execute function public.scope_cache_access_written();
create trigger scope_cache_projects_truncate after truncate on public.projects
  for each statement execute function public.scope_cache_truncated();
alter table public.projects enable always trigger scope_cache_projects;
alter table public.projects enable always trigger scope_cache_projects_update;
alter table public.projects enable always trigger scope_cache_projects_truncate;
