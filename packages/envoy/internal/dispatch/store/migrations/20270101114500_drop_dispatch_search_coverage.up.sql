-- 20270101114500_drop_dispatch_search_coverage.up.sql: no program calls dispatch_search_coverage.
--
-- It sums the older search counts and reads embeddings.dead. The server removes those tables and that column once the
-- database has switched to search upkeep and search upkeep is active (store.RetireSearchUpkeep), so the function would
-- answer old counts after the switch and fail after the removal.
--
-- A release that serves beside this schema does not call it either, so it goes on as before.
--
-- drop function locks the function alone.
drop function public.dispatch_search_coverage(text);
