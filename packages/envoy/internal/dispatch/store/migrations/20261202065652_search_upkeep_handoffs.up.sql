-- Mark handoff additions and removals for the after-commit worker. A truncate resets their
-- count in its own transaction. All three triggers lock only handoffs.
set local lock_timeout = '500ms';

create trigger search_upkeep_handoffs_insert after insert on public.handoffs
  referencing new table as new_rows for each statement execute function public.search_upkeep_count_rows('handoff');
create trigger search_upkeep_handoffs_delete after delete on public.handoffs
  referencing old table as old_rows for each statement execute function public.search_upkeep_count_rows('handoff');
create trigger search_upkeep_handoffs_truncate after truncate on public.handoffs
  for each statement execute function public.search_upkeep_truncated('handoff');
