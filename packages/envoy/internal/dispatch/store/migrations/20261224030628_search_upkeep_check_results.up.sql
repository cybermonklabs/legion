-- Mark check result additions and removals for the after-commit worker. A truncate resets
-- their count in its own transaction. All three triggers lock only check_results.
set local lock_timeout = '500ms';

create trigger search_upkeep_check_results_insert after insert on public.check_results
  referencing new table as new_rows for each statement execute function public.search_upkeep_count_rows('result');
create trigger search_upkeep_check_results_delete after delete on public.check_results
  referencing old table as old_rows for each statement execute function public.search_upkeep_count_rows('result');
create trigger search_upkeep_check_results_truncate after truncate on public.check_results
  for each statement execute function public.search_upkeep_truncated('result');
