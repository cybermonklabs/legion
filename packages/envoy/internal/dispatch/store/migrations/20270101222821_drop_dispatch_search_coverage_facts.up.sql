-- 20270101222821_drop_dispatch_search_coverage_facts.up.sql: no program calls dispatch_search_coverage_facts.
--
-- It counts the sessions of the roster that the caller sees, for a coverage report that reads with the caller's rights.
-- The report reads as the tables' owner, and no release has called the function, so a release that serves beside this
-- schema goes on as before.
--
-- drop function locks the function alone.
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_coverage_facts();
