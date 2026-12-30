-- A change to queued text or dead state sees the stored vector after taking its slot, just as
-- a vector write sees the queue. TRUNCATE would bypass these class and age transitions.
set local lock_timeout = '500ms';

create function public.search_upkeep_queue_truncate_refused() returns trigger
language plpgsql as $$
begin
  raise exception using errcode = '55000',
    message = 'cannot truncate embedding_queue: delete its rows to maintain search upkeep window classes and ages';
end $$;

create trigger search_upkeep_embedding_queue_insert after insert on public.embedding_queue
  referencing new table as new_rows for each statement execute function public.search_upkeep_embedding_rows();
create trigger search_upkeep_embedding_queue_update after update on public.embedding_queue
  referencing old table as old_rows new table as new_rows for each statement execute function public.search_upkeep_embedding_rows();
create trigger search_upkeep_embedding_queue_delete after delete on public.embedding_queue
  referencing old table as old_rows for each statement execute function public.search_upkeep_embedding_rows();
create trigger search_upkeep_embedding_queue_before_truncate before truncate on public.embedding_queue
  for each statement execute function public.search_upkeep_queue_truncate_refused();
