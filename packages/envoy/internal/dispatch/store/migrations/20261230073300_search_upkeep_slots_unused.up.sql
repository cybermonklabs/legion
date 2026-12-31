-- Empty search_upkeep_window_slots where no writer has taken a slot, as in a new database, so a
-- copy of it does not carry 65,536 rows. A database whose writers have taken slots keeps its rows:
-- a transaction with an older snapshot must still find that a slot it takes was written since, and
-- one that still runs the function of the release before needs the row to take the slot at all.
-- The first read keeps such a database from waiting for the lock. The second, under the lock, sees
-- a writer that committed in between.
set local lock_timeout = '500ms';

do $$
begin
  if exists (select from public.search_upkeep_window_slots where touched > 0) then
    return;
  end if;
  lock table public.search_upkeep_window_slots in access exclusive mode;
  if not exists (select from public.search_upkeep_window_slots where touched > 0) then
    truncate public.search_upkeep_window_slots;
  end if;
end $$;
