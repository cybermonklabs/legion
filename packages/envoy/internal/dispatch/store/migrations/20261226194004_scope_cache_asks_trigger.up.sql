-- Ask selection changes affect its replies and quoted holders even without a comment write.
-- This transaction locks asks alone under the rolling-writer wait bound.
set local lock_timeout = '500ms';

create trigger scope_cache_asks after insert or delete on public.asks
  for each row execute function public.scope_cache_source_written('ask');
create trigger scope_cache_asks_update after update on public.asks
  for each row when ((old.id,old.issue_key,old.artifact_id,old.block_artifact_id,old.anchor)
    is distinct from (new.id,new.issue_key,new.artifact_id,new.block_artifact_id,new.anchor))
  execute function public.scope_cache_source_written('ask');
create trigger scope_cache_asks_truncate after truncate on public.asks
  for each statement execute function public.scope_cache_truncated();
alter table public.asks enable always trigger scope_cache_asks;
alter table public.asks enable always trigger scope_cache_asks_update;
alter table public.asks enable always trigger scope_cache_asks_truncate;
