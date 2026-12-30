-- A component import records rows added and removed for after-commit counting. A truncate
-- sets this group's base to zero instead. Install all three triggers on components alone.
set local lock_timeout = '500ms';

create trigger search_upkeep_components_insert after insert on public.components
  referencing new table as new_rows for each statement execute function public.search_upkeep_count_rows('component');
create trigger search_upkeep_components_delete after delete on public.components
  referencing old table as old_rows for each statement execute function public.search_upkeep_count_rows('component');
create trigger search_upkeep_components_truncate after truncate on public.components
  for each statement execute function public.search_upkeep_truncated('component');
