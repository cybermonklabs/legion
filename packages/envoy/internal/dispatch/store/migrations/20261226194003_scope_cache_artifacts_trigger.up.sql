-- Artifact ownership and primary selection affect sources that consulted this identity.
-- This transaction locks artifacts alone; the 500 ms bound prevents a rolling writer wait.
set local lock_timeout = '500ms';

create trigger scope_cache_artifacts after insert or delete on public.artifacts
  for each row execute function public.scope_cache_source_written('artifact');
create trigger scope_cache_artifacts_update after update on public.artifacts
  for each row when ((old.id,old.issue_key,old.project_key,old.session_id,old.is_primary,old.ref_key)
    is distinct from (new.id,new.issue_key,new.project_key,new.session_id,new.is_primary,new.ref_key))
  execute function public.scope_cache_source_written('artifact');
create trigger scope_cache_artifacts_truncate after truncate on public.artifacts
  for each statement execute function public.scope_cache_truncated();
alter table public.artifacts enable always trigger scope_cache_artifacts;
alter table public.artifacts enable always trigger scope_cache_artifacts_update;
alter table public.artifacts enable always trigger scope_cache_artifacts_truncate;
