-- Run by hand outside a transaction. The failed-head lookup then passes over the departure history.
drop index concurrently if exists public.merge_bot_staging_left_check_not_proven;
