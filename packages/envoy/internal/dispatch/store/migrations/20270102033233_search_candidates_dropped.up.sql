-- 20270102033233_search_candidates_dropped.up.sql: no program calls the functions that found a keyword search's candidates
-- in search_items for a request.
--
-- 20261229080406 and 20261229080520 made them. Each one holds a copy of the access rule of search_items, and no route reads
-- through them: the server picks a search's candidates by project as the owner and judges each hit at its source row.
-- dispatch_search_project_share, of the same file, only served those reads. A copy of the rule that nothing calls can drift
-- from the server's rule unseen, so they go. A release that serves beside this schema does not call them either.
--
-- dispatch_search_builtin_candidates calls dispatch_search_items_statement, which calls dispatch_search_items_policy, so the
-- callers go first. drop function locks each function alone.
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_builtin_candidates(text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, jsonb);
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_condition_words(tsquery, integer, interval, jsonb);
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_items(text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, text, integer, tid[], text[], jsonb);
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_items_terms(tid[], text, jsonb);
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_project_share(text[]);
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_items_statement(text, text, boolean, boolean);
-- squawk-ignore ban-drop-function
drop function public.dispatch_search_items_policy();
