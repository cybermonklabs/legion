-- Event appends change last_seq, not the issue owner consulted by a source.
-- This transaction locks issues alone under the rolling-writer wait bound.
set local lock_timeout = '500ms';

create trigger scope_cache_issues after insert or delete on public.issues
  for each row execute function public.scope_cache_source_written('issue');
create trigger scope_cache_issues_update after update on public.issues
  for each row when ((old.key,old.project_key) is distinct from (new.key,new.project_key))
  execute function public.scope_cache_source_written('issue');
create trigger scope_cache_issues_truncate after truncate on public.issues
  for each statement execute function public.scope_cache_truncated();
alter table public.issues enable always trigger scope_cache_issues;
alter table public.issues enable always trigger scope_cache_issues_update;
alter table public.issues enable always trigger scope_cache_issues_truncate;
